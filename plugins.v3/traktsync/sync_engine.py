# -*- coding: utf-8 -*-
"""
TraktSync V3 同步引擎：媒体识别多源回退、历史身份迁移、Watchlist/自定义列表同步、精确单季删除。
"""

import datetime
import math
from typing import Any, Callable, Dict, List, Optional, Tuple
from zoneinfo import ZoneInfo

from app.chain.download import DownloadChain
from app.chain.subscribe import SubscribeChain
from app.db.oper.subscribe import SubscribeOper
from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.media import MetaInfo, resolve_media_identity
from app.schemas.types import MediaSource, MediaType, MessageType

from .client import TraktClient
from .models import (
    build_tmdb_url,
    get_tmdb_media_type,
    media_source_to_str,
    normalize_custom_lists,
    parse_list_config,
    sanitize_text,
)


def migrate_history_identity(history: Optional[List[dict]]) -> Tuple[List[dict], bool]:
    """
    幂等迁移同步历史记录：
    - 将旧版 tmdbid 迁移为成对字段 media_source / media_id（借助 resolve_media_identity）
    - 修复旧版包含中文 "电影"/"电视剧" 的 TMDB 链接为 "movie"/"tv"
    - 规范化 is_season 标记
    返回 (迁移后的列表, 是否发生了变更)
    """
    if not history:
        return [], False

    migrated: List[dict] = []
    changed = False

    for raw in history:
        if not isinstance(raw, dict):
            continue
        item = dict(raw)
        original = dict(raw)

        media_source, media_id = resolve_media_identity(
            media_source=item.get("media_source"),
            media_id=item.get("media_id"),
        )
        if not media_source or not media_id:
            legacy_tmdbid = item.get("tmdbid")
            if legacy_tmdbid not in (None, ""):
                media_source, media_id = resolve_media_identity(
                    media_source=MediaSource.TMDB,
                    media_id=str(legacy_tmdbid),
                )

        source_str = media_source_to_str(media_source) if media_source else ""
        id_str = str(media_id) if media_id not in (None, "") else ""

        if source_str and item.get("media_source") != source_str:
            item["media_source"] = source_str
        if id_str and item.get("media_id") != id_str:
            item["media_id"] = id_str

        if source_str and id_str:
            item.pop("tmdbid", None)

        expected_url = build_tmdb_url(source_str or item.get("media_source"), id_str or item.get("tmdbid"), item.get("type"))
        current_url = item.get("tmdb_url") or ""
        if expected_url and (
            not current_url
            or "/电影/" in current_url
            or "/电视剧/" in current_url
            or current_url != expected_url
        ):
            item["tmdb_url"] = expected_url

        season_val = item.get("season")
        if season_val is not None:
            try:
                season_int = int(season_val)
                if item.get("season") != season_int:
                    item["season"] = season_int
            except (TypeError, ValueError):
                pass
        is_season = item.get("season") is not None
        if item.get("is_season") is not is_season:
            item["is_season"] = is_season

        if item != original:
            changed = True
        migrated.append(item)

    return migrated, changed


def compute_history_stats(history: List[dict]) -> Dict[str, int]:
    """统计同步历史各项维度计数。"""
    movies = 0
    shows = 0
    seasons = 0
    watchlist = 0
    custom_lists = 0

    for h in history:
        tmdb_type = get_tmdb_media_type(h.get("type"))
        is_season = h.get("season") is not None or bool(h.get("is_season"))
        if tmdb_type == "movie":
            movies += 1
        elif is_season:
            seasons += 1
        else:
            shows += 1

        if (h.get("source") or "watchlist") == "watchlist":
            watchlist += 1
        else:
            custom_lists += 1

    return {
        "total": len(history),
        "movies": movies,
        "shows": shows,
        "seasons": seasons,
        "watchlist": watchlist,
        "custom_lists": custom_lists,
    }


def _extract_identity_from_mediainfo(mediainfo: Any, ids: dict) -> Tuple[Optional[MediaSource], Optional[str]]:
    """从识别结果或 Trakt IDs 提取规范化媒体身份 (media_source, media_id)。"""
    candidates = [
        (getattr(mediainfo, "media_source", None), getattr(mediainfo, "media_id", None)),
        (MediaSource.TMDB, getattr(mediainfo, "tmdb_id", None) or ids.get("tmdb")),
        (getattr(MediaSource, "DOUBAN", None), getattr(mediainfo, "douban_id", None)),
        (getattr(MediaSource, "BANGUMI", None), getattr(mediainfo, "bangumi_id", None)),
    ]
    for src, mid in candidates:
        if src and mid not in (None, ""):
            resolved_src, resolved_id = resolve_media_identity(
                media_source=src,
                media_id=str(mid),
            )
            if resolved_src and resolved_id:
                return resolved_src, str(resolved_id)
    return None, None


class TraktSyncEngine:
    """负责 Trakt 数据同步、识别回退、订阅修正与历史管理。"""

    def __init__(
        self,
        plugin: Any,
        client: TraktClient,
        sync_type: str = "all",
        add_and_enable: bool = True,
        notify: bool = True,
        custom_lists: Any = "",
        on_sync_completed: Optional[Callable[[str], None]] = None,
    ):
        self.plugin = plugin
        self.client = client
        self.sync_type = sync_type or "all"
        self.add_and_enable = bool(add_and_enable)
        self.notify = bool(notify)
        self.custom_lists = custom_lists
        self.on_sync_completed = on_sync_completed

    @staticmethod
    def _now_local() -> datetime.datetime:
        tz_name = getattr(settings, "TZ", None) or "Asia/Shanghai"
        return datetime.datetime.now(tz=ZoneInfo(tz_name))

    @staticmethod
    def _init_sync_stats() -> Dict[str, int]:
        return {
            "movies_added": 0,
            "shows_added": 0,
            "movies_exists": 0,
            "shows_exists": 0,
            "errors": 0,
        }

    def _load_history(self) -> List[dict]:
        raw = self.plugin.get_data("history") or []
        history, changed = migrate_history_identity(raw)
        if changed:
            self.plugin.save_data("history", history)
        return history

    @staticmethod
    def _build_meta(
        title: str,
        year: Any,
        media_type: MediaType,
        season_number: Optional[int] = None,
        imdb_id: Optional[str] = None,
        tvdb_id: Optional[str] = None,
    ) -> MetaInfo:
        meta = MetaInfo(title or "")
        meta.year = str(year) if year else None
        meta.type = media_type
        if season_number is not None:
            meta.begin_season = season_number
        if imdb_id:
            setattr(meta, "imdbid", imdb_id)
        if tvdb_id:
            setattr(meta, "tvdbid", tvdb_id)
            setattr(meta, "tvdb_id", tvdb_id)
        return meta

    def _recognize_call(self, **kwargs) -> Any:
        chain = getattr(self.plugin, "chain", None)
        if not chain:
            return None
        return chain.recognize_media(**kwargs)

    def _recognize_with_fallback(
        self,
        title: str,
        year: Any,
        media_type: MediaType,
        ids: dict,
        season_number: Optional[int] = None,
    ) -> Tuple[Any, MetaInfo]:
        """
        多源媒体识别回退链：
        1. TMDB ID (`ids.tmdb`)
        2. IMDb ID (`ids.imdb`)
        3. TVDB ID (`ids.tvdb`)
        4. `MetaInfo(title)` + `year`
        """
        tmdb_id = ids.get("tmdb")
        imdb_id = ids.get("imdb")
        tvdb_id = ids.get("tvdb")

        base_meta = self._build_meta(title, year, media_type, season_number)

        if tmdb_id not in (None, ""):
            mediainfo = self._recognize_call(
                meta=base_meta,
                mtype=media_type,
                media_source=MediaSource.TMDB,
                media_id=str(tmdb_id),
            )
            if mediainfo:
                return mediainfo, base_meta

        if imdb_id:
            meta_imdb = self._build_meta(title, year, media_type, season_number, imdb_id=str(imdb_id))
            imdb_source = getattr(MediaSource, "IMDB", None)
            if imdb_source is not None:
                mediainfo = self._recognize_call(
                    meta=meta_imdb,
                    mtype=media_type,
                    media_source=imdb_source,
                    media_id=str(imdb_id),
                )
                if mediainfo:
                    return mediainfo, meta_imdb
            mediainfo = self._recognize_call(meta=meta_imdb, mtype=media_type)
            if mediainfo:
                return mediainfo, meta_imdb

        if tvdb_id not in (None, ""):
            meta_tvdb = self._build_meta(title, year, media_type, season_number, tvdb_id=str(tvdb_id))
            tvdb_source = getattr(MediaSource, "TVDB", None)
            if tvdb_source is not None:
                mediainfo = self._recognize_call(
                    meta=meta_tvdb,
                    mtype=media_type,
                    media_source=tvdb_source,
                    media_id=str(tvdb_id),
                )
                if mediainfo:
                    return mediainfo, meta_tvdb
            mediainfo = self._recognize_call(meta=meta_tvdb, mtype=media_type)
            if mediainfo:
                return mediainfo, meta_tvdb

        if title:
            meta_title = self._build_meta(title, year, media_type, season_number)
            mediainfo = self._recognize_call(meta=meta_title, mtype=media_type)
            if mediainfo:
                return mediainfo, meta_title

        return None, base_meta

    @staticmethod
    def _history_contains(
        history: List[dict],
        media_source: str,
        media_id: str,
        season: Optional[int],
    ) -> bool:
        target_source = media_source_to_str(media_source)
        target_id = str(media_id)
        for h in history:
            h_season = h.get("season")
            if h_season != season:
                continue
            h_src = media_source_to_str(h.get("media_source") or ("tmdb" if h.get("tmdbid") else ""))
            h_id = str(h.get("media_id") if h.get("media_id") not in (None, "") else (h.get("tmdbid") or ""))
            if h_src == target_source and h_id == target_id:
                return True
        return False

    @staticmethod
    def _is_subscribed(media_source: Any, media_id: str, season: Optional[int] = None) -> bool:
        return bool(
            SubscribeOper().exists(
                media_source=media_source,
                media_id=str(media_id),
                season=season,
            )
        )

    def _add_subscribe(
        self,
        mediainfo: Any,
        media_source: MediaSource,
        media_id: str,
        season: Optional[int] = None,
    ) -> Optional[int]:
        try:
            desired_state = "N" if self.add_and_enable else "S"
            logger.info(f"添加订阅: {mediainfo.title_year}, desired_state={desired_state}")

            subscribe_id, msg = SubscribeChain().add(
                title=mediainfo.title,
                year=mediainfo.year,
                mtype=mediainfo.type,
                media_source=media_source,
                media_id=str(media_id),
                season=season if mediainfo.type == MediaType.TV else None,
                exist_ok=True,
                username="Trakt想看",
                state=desired_state,
            )
            if subscribe_id:
                status_text = "激活" if desired_state == "N" else "暂停"
                logger.info(f"添加订阅成功: {mediainfo.title_year} (id={subscribe_id}, {status_text})")
                return subscribe_id

            logger.error(f"添加订阅失败: {mediainfo.title_year} - {msg}")
            return None
        except Exception as err:
            logger.error(f"添加订阅异常: {mediainfo.title_year} - {sanitize_text(err)}")
            return None

    def fix_subscribe_states(self, subscribe_ids: List[int]) -> int:
        """
        批量修正本次新增订阅的状态：
        - add_and_enable=True 时，N（待搜索）与 R（订阅中）均视为合法激活状态，不回退 R->N
        - add_and_enable=False 时，强制维持 S（暂停）
        """
        if not subscribe_ids:
            return 0

        valid_states = ("N", "R") if self.add_and_enable else ("S",)
        target_state = "N" if self.add_and_enable else "S"
        fixed_count = 0
        oper = SubscribeOper()

        for sid in subscribe_ids:
            try:
                subscribe = oper.get(sid)
                if subscribe and getattr(subscribe, "state", None) not in valid_states:
                    oper.update(sid, {"state": target_state})
                    logger.info(
                        f"订阅状态已修正: {getattr(subscribe, 'name', sid)} (id={sid}), "
                        f"{subscribe.state} -> {target_state}"
                    )
                    fixed_count += 1
            except Exception as err:
                logger.error(f"修正订阅状态异常: id={sid} - {sanitize_text(err)}")

        return fixed_count

    def _sync_media(
        self,
        media_data: dict,
        media_type: MediaType,
        history: List[dict],
        source: str = "watchlist",
        season_number: Optional[int] = None,
    ) -> Optional[dict]:
        """同步单个电影、整剧或单季的统一入口。"""
        if not isinstance(media_data, dict):
            return None

        title = media_data.get("title") or ""
        year = media_data.get("year")
        ids = media_data.get("ids") or {}
        tmdb_id = ids.get("tmdb")

        if not any([tmdb_id, ids.get("imdb"), ids.get("tvdb"), title]):
            logger.debug("Trakt 条目缺少全部识别信息，跳过")
            return None

        if tmdb_id not in (None, "") and self._history_contains(history, "tmdb", str(tmdb_id), season_number):
            logger.debug(f"{title} ({year}) [TMDB: {tmdb_id}, S={season_number}] 已处理过，跳过")
            return None

        mediainfo, meta = self._recognize_with_fallback(
            title=title,
            year=year,
            media_type=media_type,
            ids=ids,
            season_number=season_number,
        )
        if not mediainfo:
            label = "电影" if media_type == MediaType.MOVIE else "剧集"
            season_hint = f" 第{season_number}季" if season_number is not None else ""
            logger.warning(f"无法识别{label}: {title} ({year}){season_hint}")
            return None

        resolved_source, resolved_id = _extract_identity_from_mediainfo(mediainfo, ids)
        if not resolved_source or not resolved_id:
            logger.warning(f"无法确定媒体身份: {title} ({year})")
            return None

        source_str = media_source_to_str(resolved_source)
        if self._history_contains(history, source_str, resolved_id, season_number):
            logger.debug(f"{mediainfo.title_year} [{source_str}:{resolved_id}, S={season_number}] 已在历史中，跳过")
            return None

        exist_flag, _ = DownloadChain().get_no_exists_info(meta=meta, mediainfo=mediainfo)
        subscribe_id: Optional[int] = None

        if exist_flag:
            action = "exist"
            is_new = False
        elif self._is_subscribed(resolved_source, resolved_id, season=season_number):
            action = "subscribe"
            is_new = False
        else:
            subscribe_id = self._add_subscribe(mediainfo, resolved_source, resolved_id, season=season_number)
            is_new = subscribe_id is not None
            if is_new:
                action = "subscribe" if self.add_and_enable else "add"
            else:
                action = "exist"

        mtype_val = mediainfo.type.value if hasattr(mediainfo.type, "value") else str(mediainfo.type)
        display_title = f"{mediainfo.title_year} 第{season_number}季" if season_number is not None else mediainfo.title_year
        history_item = {
            "action": action,
            "title": display_title,
            "type": mtype_val,
            "year": str(mediainfo.year) if mediainfo.year else (str(year) if year else None),
            "season": season_number,
            "is_season": season_number is not None,
            "poster": mediainfo.get_poster_image(),
            "overview": mediainfo.overview,
            "media_source": source_str,
            "media_id": str(resolved_id),
            "tmdb_url": build_tmdb_url(source_str, resolved_id, mediainfo.type),
            "source": source,
            "time": self._now_local().strftime("%Y-%m-%d %H:%M:%S"),
        }

        return {
            "is_new": is_new,
            "subscribe_id": subscribe_id,
            "history": history_item,
        }

    def _record_result(
        self,
        result: Optional[dict],
        is_movie: bool,
        history: List[dict],
        stats: Dict[str, int],
        new_subscribe_ids: List[int],
    ) -> None:
        if not result:
            return
        added_key = "movies_added" if is_movie else "shows_added"
        exists_key = "movies_exists" if is_movie else "shows_exists"
        if result.get("is_new"):
            stats[added_key] += 1
            if result.get("subscribe_id"):
                new_subscribe_ids.append(result["subscribe_id"])
        else:
            stats[exists_key] += 1
        history.append(result["history"])

    def _sync_watchlist_into(
        self,
        history: List[dict],
        stats: Dict[str, int],
        new_subscribe_ids: List[int],
    ) -> None:
        if self.sync_type in ("all", "movie"):
            movies = self.client.get_watchlist_movies()
            if movies:
                logger.info(f"获取到 {len(movies)} 部 Trakt 想看电影")
                for item in movies:
                    try:
                        res = self._sync_media(item.get("movie", {}), MediaType.MOVIE, history, source="watchlist")
                        self._record_result(res, True, history, stats, new_subscribe_ids)
                    except Exception as err:
                        logger.error(f"同步电影失败: {sanitize_text(err)}")
                        stats["errors"] += 1

        if self.sync_type in ("all", "tv", "show"):
            shows = self.client.get_watchlist_shows()
            if shows:
                logger.info(f"获取到 {len(shows)} 部 Trakt 想看剧集（整剧）")
                for item in shows:
                    try:
                        res = self._sync_media(item.get("show", {}), MediaType.TV, history, source="watchlist")
                        self._record_result(res, False, history, stats, new_subscribe_ids)
                    except Exception as err:
                        logger.error(f"同步剧集失败: {sanitize_text(err)}")
                        stats["errors"] += 1

        if self.sync_type in ("all", "tv", "season"):
            seasons = self.client.get_watchlist_seasons()
            if seasons:
                logger.info(f"获取到 {len(seasons)} 个 Trakt 想看单季")
                for item in seasons:
                    try:
                        season_number = (item.get("season") or {}).get("number")
                        if season_number is None:
                            logger.warning("Trakt 想看单季条目缺少季号，跳过")
                            continue
                        res = self._sync_media(
                            item.get("show", {}),
                            MediaType.TV,
                            history,
                            source="watchlist",
                            season_number=int(season_number),
                        )
                        self._record_result(res, False, history, stats, new_subscribe_ids)
                    except Exception as err:
                        logger.error(f"同步单季失败: {sanitize_text(err)}")
                        stats["errors"] += 1

    def _sync_custom_lists_into(
        self,
        history: List[dict],
        stats: Dict[str, int],
        new_subscribe_ids: List[int],
    ) -> None:
        list_configs = normalize_custom_lists(self.custom_lists)
        if not list_configs:
            return

        logger.info("开始同步 Trakt 自定义列表...")
        for list_config in list_configs:
            username, list_id = parse_list_config(list_config)
            if not username or not list_id:
                logger.error(f"无效的列表配置: {list_config}")
                stats["errors"] += 1
                continue

            logger.info(f"同步自定义列表: {username}/{list_id}")
            items = self.client.get_custom_list_items(username, list_id)
            if not items:
                logger.warning(f"未获取到列表内容: {username}/{list_id}")
                continue

            logger.info(f"获取到 {len(items)} 个列表项")
            list_source = f"{username}/{list_id}"

            for item in items:
                try:
                    item_type = item.get("type")
                    if item_type == "movie":
                        res = self._sync_media(item.get("movie", {}), MediaType.MOVIE, history, source=list_source)
                        self._record_result(res, True, history, stats, new_subscribe_ids)
                    elif item_type == "show":
                        res = self._sync_media(item.get("show", {}), MediaType.TV, history, source=list_source)
                        self._record_result(res, False, history, stats, new_subscribe_ids)
                    elif item_type == "season":
                        season_number = (item.get("season") or {}).get("number")
                        if season_number is None:
                            logger.warning(f"自定义列表 {list_source} 中单季条目缺少季号，跳过")
                            continue
                        res = self._sync_media(
                            item.get("show", {}),
                            MediaType.TV,
                            history,
                            source=list_source,
                            season_number=int(season_number),
                        )
                        self._record_result(res, False, history, stats, new_subscribe_ids)
                    else:
                        logger.debug(f"跳过不支持的列表项类型: {item_type}")
                except Exception as err:
                    logger.error(f"同步列表项失败: {sanitize_text(err)}")
                    stats["errors"] += 1

    def _send_notification(self, stats: Dict[str, int]) -> None:
        total_added = stats["movies_added"] + stats["shows_added"]
        if total_added == 0 and stats["errors"] == 0:
            return

        parts = []
        if stats["movies_added"] > 0:
            parts.append(f"新增电影：{stats['movies_added']} 部")
        if stats["shows_added"] > 0:
            parts.append(f"新增剧集：{stats['shows_added']} 部")
        if stats["movies_exists"] > 0 or stats["shows_exists"] > 0:
            parts.append(f"已存在：{stats['movies_exists'] + stats['shows_exists']} 部")
        if stats["errors"] > 0:
            parts.append(f"错误：{stats['errors']} 个")

        self.plugin.post_message(
            mtype=MessageType.Subscribe,
            title="Trakt想看同步完成",
            text="\n".join(parts),
        )

    def sync(self, scope: str = "all") -> Dict[str, Any]:
        """
        执行同步：
        - scope="all"：同步 Watchlist 与自定义列表
        - scope="watchlist"：仅同步 Watchlist
        - scope="custom_lists"：仅同步自定义列表
        """
        stats = self._init_sync_stats()

        if scope == "custom_lists":
            if not normalize_custom_lists(self.custom_lists):
                logger.warning("未配置自定义列表，跳过同步")
                return {**stats, "scope": scope, "last_sync_time": ""}
            if not self.client.client_id:
                logger.error("同步自定义列表需要填写 Trakt Client ID")
                stats["errors"] += 1
                return {**stats, "scope": scope, "last_sync_time": ""}
            if self.client.auth_mode == "device" and self.client.refresh_token:
                self.client.refresh_access_token()
        else:
            if not self.client.ensure_ready_for_sync():
                stats["errors"] += 1
                return {**stats, "scope": scope, "last_sync_time": ""}

        history = self._load_history()
        new_subscribe_ids: List[int] = []

        if scope in ("all", "watchlist"):
            self._sync_watchlist_into(history, stats, new_subscribe_ids)
        if scope in ("all", "custom_lists"):
            self._sync_custom_lists_into(history, stats, new_subscribe_ids)

        if new_subscribe_ids:
            self.fix_subscribe_states(new_subscribe_ids)

        last_sync_time = self._now_local().strftime("%Y-%m-%d %H:%M:%S")
        self.plugin.save_data("history", history)
        if self.on_sync_completed:
            self.on_sync_completed(last_sync_time)

        if self.notify:
            self._send_notification(stats)

        logger.info(
            f"Trakt同步({scope})完成: 新增电影 {stats['movies_added']} 部，"
            f"新增剧集 {stats['shows_added']} 部，已存在电影 {stats['movies_exists']} 部，"
            f"已存在剧集 {stats['shows_exists']} 部，错误 {stats['errors']} 个"
        )
        return {**stats, "scope": scope, "last_sync_time": last_sync_time}

    def query_history(
        self,
        keyword: Optional[str] = None,
        source: Optional[str] = None,
        media_type: Optional[str] = None,
        action: Optional[str] = None,
        page: int = 1,
        page_size: int = 20,
    ) -> Dict[str, Any]:
        """查询、筛选并分页同步历史记录。"""
        history = self._load_history()
        stats = compute_history_stats(history)
        sources = sorted({h.get("source") or "watchlist" for h in history if (h.get("source") or "watchlist") != "watchlist"})

        filtered = list(history)
        if keyword:
            kw = keyword.strip().lower()
            filtered = [
                h for h in filtered
                if kw in (h.get("title") or "").lower()
                or kw in str(h.get("media_id") or "").lower()
                or kw in str(h.get("year") or "").lower()
                or kw in str(h.get("source") or "").lower()
            ]

        if source and source != "all":
            if source == "watchlist":
                filtered = [h for h in filtered if (h.get("source") or "watchlist") == "watchlist"]
            elif source == "custom":
                filtered = [h for h in filtered if (h.get("source") or "watchlist") != "watchlist"]
            else:
                filtered = [h for h in filtered if (h.get("source") or "watchlist") == source]

        if media_type and media_type != "all":
            if media_type == "movie":
                filtered = [h for h in filtered if get_tmdb_media_type(h.get("type")) == "movie"]
            elif media_type == "tv":
                filtered = [h for h in filtered if get_tmdb_media_type(h.get("type")) == "tv"]
            elif media_type == "show":
                filtered = [
                    h for h in filtered
                    if get_tmdb_media_type(h.get("type")) == "tv" and h.get("season") is None
                ]
            elif media_type == "season":
                filtered = [h for h in filtered if h.get("season") is not None]

        if action and action != "all":
            filtered = [h for h in filtered if h.get("action") == action]

        filtered.sort(key=lambda x: x.get("time") or "", reverse=True)

        safe_page_size = max(1, min(100, int(page_size or 20)))
        total = len(filtered)
        total_pages = max(1, math.ceil(total / safe_page_size))
        safe_page = max(1, min(total_pages, int(page or 1)))
        start = (safe_page - 1) * safe_page_size
        page_items = filtered[start : start + safe_page_size]

        return {
            "items": page_items,
            "total": total,
            "page": safe_page,
            "page_size": safe_page_size,
            "total_pages": total_pages,
            "sources": sources,
            "stats": stats,
        }

    def delete_history(
        self,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
        tmdbid: Optional[str] = None,
        season: Optional[int] = None,
        delete_subscribe: bool = False,
    ) -> Dict[str, Any]:
        """
        按 (media_source, media_id, season) 精确删除单条同步记录；
        当 delete_subscribe=True 时，仅删除匹配同媒体身份且同季号（或同为整剧/电影）的订阅，
        确保删除第 2 季不会误删第 1 季。
        """
        raw_id = media_id if media_id not in (None, "") else tmdbid
        if raw_id in (None, ""):
            raise ValueError("缺少媒体标识 media_id / tmdbid")

        resolved_source, resolved_id = resolve_media_identity(
            media_source=media_source or MediaSource.TMDB,
            media_id=str(raw_id),
        )
        if not resolved_source:
            resolved_source = MediaSource.TMDB
        target_source_str = media_source_to_str(resolved_source)
        target_id_str = str(resolved_id or raw_id)
        target_season = int(season) if season is not None else None

        history = self._load_history()
        kept_history: List[dict] = []
        deleted_history = 0

        for item in history:
            item_src = media_source_to_str(item.get("media_source") or ("tmdb" if item.get("tmdbid") else ""))
            item_id = str(item.get("media_id") if item.get("media_id") not in (None, "") else (item.get("tmdbid") or ""))
            item_season = int(item["season"]) if item.get("season") is not None else None
            if item_src == target_source_str and item_id == target_id_str and item_season == target_season:
                deleted_history += 1
            else:
                kept_history.append(item)

        if deleted_history == 0:
            return {
                "found": False,
                "deleted_history": 0,
                "deleted_subscribes": 0,
                "delete_subscribe": bool(delete_subscribe),
            }

        self.plugin.save_data("history", kept_history)

        deleted_subscribes = 0
        if delete_subscribe:
            subscribeoper = SubscribeOper()
            subscribes = subscribeoper.list_by_media_identity(
                media_source=resolved_source,
                media_id=target_id_str,
            ) or []
            for sub in subscribes:
                sub_season_raw = getattr(sub, "season", None)
                sub_season = int(sub_season_raw) if sub_season_raw is not None else None
                if sub_season == target_season:
                    subscribeoper.delete(sub.id)
                    deleted_subscribes += 1
                    logger.info(
                        f"已精确删除订阅: id={sub.id}, {target_source_str}:{target_id_str}, season={target_season}"
                    )

        return {
            "found": True,
            "deleted_history": deleted_history,
            "deleted_subscribes": deleted_subscribes,
            "delete_subscribe": bool(delete_subscribe),
        }
