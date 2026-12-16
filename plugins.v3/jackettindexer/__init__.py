# -*- coding: utf-8 -*-
"""
JackettIndexer Plugin for MoviePilot V3 (v3.1.0)

Integrates Jackett Torznab indexers into MoviePilot V3 with:
- Pure V3 SDK imports and host-managed CronTrigger scheduling
- Thin, clone-safe ContextVar search context bridge + Sites Management filtering
- Bounded Semaphore(6) asyncio.gather concurrency via AsyncRequestUtils
- Secure ElementTree XML parsing rejecting DOCTYPE/ENTITY & >10MB payloads
- Dynamic settings.MUSIC_ENABLE category & pure-music indexer linkage
- Concrete schemas.Response[T] APIs, authenticated RSS copy endpoint & log sanitization
- Vue 3 Module Federation Config & Workbench UI
"""

import asyncio
import contextvars
import copy
import threading
import traceback
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple, Type
from zoneinfo import ZoneInfo

from apscheduler.triggers.cron import CronTrigger

from app.db.oper.site import SiteOper
from app.db.oper.systemconfig import SystemConfigOper
from app.schemas.types import EventType, MediaType, SystemConfigKey
from app.sdk.config import settings
from app.sdk.events import Event, eventmanager
from app.sdk.logging import logger
from app.sdk.media import TorrentInfo
from app.sdk.network import SitesHelper
from app.sdk.plugin import _PluginBase

from .agenttool import ListIndexersTool, SearchTorrentsTool
from .api import JackettApi
from .client import JackettClient
from .parser import (
    build_indexer_dict,
    build_rss_url,
    extract_indexer_id,
    get_search_categories,
    get_site_attr,
    indexer_supports_media_type,
    is_english_keyword,
    is_imdb_id,
    is_music_enabled,
    parse_torznab_xml,
    sanitize_config,
    sanitize_url,
    torrent_to_dict,
)
from .search_context import (
    get_current_search_context,
    register_search_context_bridge,
    resolve_effective_keyword,
    unregister_search_context_bridge,
)


def _run_async_safely(coro: Any) -> Any:
    """Execute an async coroutine safely from sync entrypoints while preserving ContextVars."""
    try:
        asyncio.get_running_loop()
    except RuntimeError:
        return asyncio.run(coro)

    ctx = contextvars.copy_context()
    with ThreadPoolExecutor(max_workers=1) as pool:
        return pool.submit(ctx.run, asyncio.run, coro).result()


class JackettIndexer(_PluginBase):
    """
    Jackett Indexer Plugin for MoviePilot V3.
    """

    plugin_name = "Jackett索引器"
    plugin_desc = "集成Jackett索引器搜索，支持Torznab协议多站点搜索。仅索引私有和半公开站点。"
    plugin_icon = "Jackett_A.png"
    plugin_version = "3.1.0"
    plugin_author = "Claude"
    author_url = "https://github.com/mitlearn/MoviePilot-PluginsV2"
    plugin_config_prefix = "jackettindexer_"
    plugin_order = 15
    auth_level = 2

    JACKETT_DOMAIN = "jackett_indexer.claude"

    def __init__(self) -> None:
        super().__init__()
        self._enabled: bool = False
        self._host: str = ""
        self._api_key: str = ""
        self._proxy: bool = False
        self._cron: str = "0 0 */12 * *"
        self._onlyonce: bool = False
        self._config: Dict[str, Any] = {}
        self._indexers: List[Dict[str, Any]] = []
        self._indexers_lock = threading.RLock()
        self._sites_helper: Optional[SitesHelper] = None
        self._client: Optional[JackettClient] = None
        self._last_update: Optional[datetime] = None
        self._last_online: Optional[bool] = None
        self._last_latency_ms: Optional[int] = None
        self._api_adapter = JackettApi(self)

    @staticmethod
    def _resolve_timezone() -> ZoneInfo:
        tz_name = getattr(settings, "TZ", None) or "Asia/Shanghai"
        try:
            return ZoneInfo(str(tz_name))
        except Exception:
            return ZoneInfo("Asia/Shanghai")

    def init_plugin(self, config: Optional[dict] = None) -> None:
        """Initialize plugin configuration, cached indexers, and ContextVar search bridge."""
        logger.info(f"【{self.plugin_name}】开始初始化插件")
        logger.debug(f"【{self.plugin_name}】收到配置：{sanitize_config(config)}")

        self.stop_service()
        self._config = dict(config or {})

        if config:
            self._enabled = bool(config.get("enabled", False))
            self._host = str(config.get("host") or "").strip().rstrip("/")
            self._api_key = str(config.get("api_key") or "").strip()
            self._proxy = bool(config.get("proxy", False))
            self._cron = str(config.get("cron") or "0 0 */12 * *").strip()
            self._onlyonce = bool(config.get("onlyonce", False))

        if not self._enabled:
            logger.info(f"【{self.plugin_name}】插件未启用")
            return

        host_err = JackettClient.validate_host(self._host)
        if host_err:
            logger.error(f"【{self.plugin_name}】配置错误：{host_err}")
            return

        if not self._api_key:
            logger.error(f"【{self.plugin_name}】配置错误：缺少 API 密钥")
            return

        if self._cron:
            try:
                CronTrigger.from_crontab(self._cron, timezone=self._resolve_timezone())
            except (ValueError, TypeError) as exc:
                logger.error(f"【{self.plugin_name}】同步周期 Cron 表达式无效 ({self._cron})：{exc}")

        self._sites_helper = SitesHelper()
        self._client = JackettClient(
            host=self._host,
            api_key=self._api_key,
            proxy=self._proxy,
            plugin_name=self.plugin_name,
        )

        self._load_cached_indexers()
        if not self._indexers and not self._onlyonce:
            logger.info(f"【{self.plugin_name}】开始获取索引器...")
            self._fetch_and_build_indexers()

        self._register_indexers_to_helper()
        register_search_context_bridge(id(self), self.plugin_name)

        with self._indexers_lock:
            count = len(self._indexers)
        logger.info(f"【{self.plugin_name}】插件初始化完成，共加载 {count} 个索引器")

    def _load_cached_indexers(self) -> None:
        try:
            cached = self.get_data("indexers")
            if isinstance(cached, list) and cached:
                sanitized_list: List[Dict[str, Any]] = []
                for item in cached:
                    if not isinstance(item, dict):
                        continue
                    item_copy = copy.deepcopy(item)
                    item_copy.pop("search", None)
                    item_copy.pop("rss", None)
                    item_copy.setdefault("language", "en")
                    idx_id = extract_indexer_id(item_copy)
                    if idx_id:
                        item_copy["indexer_id"] = idx_id
                        sanitized_list.append(item_copy)
                with self._indexers_lock:
                    self._indexers = sanitized_list

            cached_update = self.get_data("last_update")
            if isinstance(cached_update, str) and cached_update:
                try:
                    self._last_update = datetime.fromisoformat(cached_update)
                except ValueError:
                    pass
        except Exception as exc:
            logger.debug(f"【{self.plugin_name}】读取索引器缓存跳过：{sanitize_url(exc, self._api_key)}")

    def _save_cached_indexers(self, indexers: List[Dict[str, Any]]) -> None:
        try:
            self.save_data("indexers", indexers)
            if self._last_update:
                self.save_data("last_update", self._last_update.isoformat())
        except Exception as exc:
            logger.debug(f"【{self.plugin_name}】保存索引器缓存跳过：{sanitize_url(exc, self._api_key)}")

    def _register_indexers_to_helper(self) -> None:
        if not self._sites_helper:
            self._sites_helper = SitesHelper()
        with self._indexers_lock:
            indexers = copy.deepcopy(self._indexers)
        for indexer in indexers:
            domain = indexer.get("domain", "")
            if not domain:
                continue
            indexer.pop("search", None)
            self._sites_helper.add_indexer(domain, indexer)
            logger.debug(
                f"【{self.plugin_name}】注册虚拟站点定义：{indexer.get('name')} (domain: {domain})"
            )

    def get_state(self) -> bool:
        """Return whether the plugin is enabled."""
        return bool(self._enabled)

    def stop_service(self) -> None:
        """Clean up ContextVar search bridge and runtime memory state."""
        try:
            unregister_search_context_bridge(id(self), self.plugin_name)
            with self._indexers_lock:
                indexer_count = len(self._indexers)
                self._indexers = []
            if indexer_count:
                logger.info(
                    f"【{self.plugin_name}】服务已停止，{indexer_count} 个站点保留在站点管理中"
                )
        except Exception as exc:
            logger.error(f"【{self.plugin_name}】停止服务异常：{sanitize_url(exc, self._api_key)}")

    def get_service(self) -> List[Dict[str, Any]]:
        """Register host-managed periodic sync service and optional one-shot date trigger."""
        services: List[Dict[str, Any]] = []
        if not self._enabled or not self._host or not self._api_key:
            return services

        clone_id = str(getattr(self, "_plugin_id", "") or "")
        job_prefix = f"{clone_id}_" if clone_id and clone_id != self.__class__.__name__ else self.plugin_config_prefix

        tz = self._resolve_timezone()
        if self._cron:
            try:
                services.append(
                    {
                        "id": f"{job_prefix}sync",
                        "name": f"{self.plugin_name}定时同步",
                        "trigger": CronTrigger.from_crontab(self._cron, timezone=tz),
                        "func": self._sync_indexers,
                        "kwargs": {},
                    }
                )
            except (ValueError, TypeError) as exc:
                logger.error(f"【{self.plugin_name}】定时任务注册失败：{exc}")

        if self._onlyonce:
            services.append(
                {
                    "id": f"{job_prefix}onlyonce",
                    "name": f"{self.plugin_name}立即同步一次",
                    "trigger": "date",
                    "func": self._sync_indexers,
                    "kwargs": {
                        "run_date": datetime.now(tz=tz) + timedelta(seconds=3),
                    },
                }
            )
            self._onlyonce = False
            if self._config:
                self._config["onlyonce"] = False
                try:
                    self.update_config(dict(self._config))
                except Exception as exc:
                    logger.debug(f"【{self.plugin_name}】重置 onlyonce 配置标志失败：{exc}")

        return services

    @staticmethod
    def get_render_mode() -> Tuple[str, Optional[str]]:
        """Enable Vue 3 Module Federation mode when dist/assets/remoteEntry.js is present."""
        remote_entry = Path(__file__).resolve().parent / "dist" / "assets" / "remoteEntry.js"
        if remote_entry.is_file():
            return "vue", "dist/assets"
        return "vuetify", None

    async def async_fetch_and_build_indexers(self) -> Tuple[bool, Dict[str, int]]:
        """Fetch indexers from Jackett concurrently and rebuild filtered cache."""
        stats = {
            "total": 0,
            "filtered_public": 0,
            "filtered_xxx": 0,
            "filtered_music": 0,
        }
        if not self._client:
            return False, stats

        try:
            music_on = is_music_enabled()
            pairs = await self._client.async_get_indexers_with_caps(
                music_enable=music_on,
                concurrency=JackettClient.MAX_CONCURRENCY,
            )
            if not pairs:
                logger.warning(f"【{self.plugin_name}】未获取到索引器列表")
                return False, stats

            built_indexers: List[Dict[str, Any]] = []
            for idx_data, caps_result in pairs:
                indexer_dict, skip_reason = build_indexer_dict(
                    indexer=idx_data,
                    caps_result=caps_result,
                    host=self._host,
                    plugin_name=self.plugin_name,
                )
                if skip_reason == "public":
                    stats["filtered_public"] += 1
                    logger.info(
                        f"【{self.plugin_name}】过滤公开站点：{idx_data.get('title', 'Unknown')}"
                    )
                    continue
                if skip_reason == "xxx":
                    stats["filtered_xxx"] += 1
                    logger.debug(
                        f"【{self.plugin_name}】过滤仅XXX分类站点：{idx_data.get('title', 'Unknown')}"
                    )
                    continue
                if skip_reason == "music":
                    stats["filtered_music"] += 1
                    logger.debug(
                        f"【{self.plugin_name}】系统音乐未开启，过滤纯音乐站点：{idx_data.get('title', 'Unknown')}"
                    )
                    continue
                if not indexer_dict:
                    logger.warning(
                        f"【{self.plugin_name}】跳过无有效分类的索引器：{idx_data.get('title', 'Unknown')}"
                    )
                    continue
                built_indexers.append(indexer_dict)

            with self._indexers_lock:
                self._indexers = built_indexers
            stats["total"] = len(built_indexers)
            self._last_update = datetime.now()
            self._last_online = True
            self._save_cached_indexers(built_indexers)

            logger.info(
                f"【{self.plugin_name}】成功获取 {stats['total']} 个索引器（私有+半私有），"
                f"过滤公开 {stats['filtered_public']} 个、XXX {stats['filtered_xxx']} 个、"
                f"纯音乐 {stats['filtered_music']} 个"
            )
            return True, stats
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】获取索引器异常：{sanitize_url(exc, self._api_key)}\n"
                f"{traceback.format_exc()}"
            )
            return False, stats

    def _fetch_and_build_indexers(self) -> bool:
        ok, _ = _run_async_safely(self.async_fetch_and_build_indexers())
        return ok

    async def async_sync_indexers(self) -> Tuple[bool, Dict[str, int]]:
        """Async sync: fetch indexers and register capability definitions into SitesHelper."""
        ok, stats = await self.async_fetch_and_build_indexers()
        if not ok:
            logger.warning(f"【{self.plugin_name}】索引器同步失败")
            return False, stats
        self._register_indexers_to_helper()
        return True, stats

    def _sync_indexers(self) -> bool:
        """Sync wrapper invoked by APScheduler CronTrigger / DateTrigger."""
        ok, _ = _run_async_safely(self.async_sync_indexers())
        return ok

    async def async_sync_sites_to_db(
        self,
        target_ids: Optional[List[str]] = None,
    ) -> Dict[str, Any]:
        """Register plugin indexers into MoviePilot's SiteOper site management."""
        with self._indexers_lock:
            indexers = list(self._indexers)

        if target_ids is not None:
            wanted = set(target_ids)
            indexers = [
                idx for idx in indexers if extract_indexer_id(idx) in wanted
            ]

        oper = SiteOper()
        existing_sites = (
            await oper.async_list()
            if hasattr(oper, "async_list")
            else await asyncio.to_thread(oper.list)
        ) or []
        existing_ids = {
            idx_id
            for s in existing_sites
            if (idx_id := extract_indexer_id(s))
        }

        added = 0
        skipped = 0
        failed = 0
        synced_domains: List[str] = []
        music_on = is_music_enabled()

        for indexer in indexers:
            idx_id = extract_indexer_id(indexer)
            domain = str(indexer.get("domain") or "")
            if not idx_id or not domain:
                failed += 1
                continue
            if idx_id in existing_ids:
                skipped += 1
                synced_domains.append(domain)
                continue

            rss_url = build_rss_url(
                host=self._host,
                api_key=self._api_key,
                indexer_name=idx_id,
                category=indexer.get("category"),
                music_enable=music_on,
            )
            ok, msg = await asyncio.to_thread(
                oper.add,
                name=str(indexer.get("name") or domain),
                domain=domain,
                url=f"http://{domain}/",
                rss=rss_url,
                public=False,
                is_active=True,
            )
            if ok:
                added += 1
                existing_ids.add(idx_id)
                synced_domains.append(domain)
                logger.info(
                    f"【{self.plugin_name}】已添加到站点管理：{indexer.get('name')} ({domain})"
                )
            elif "已存在" in str(msg):
                skipped += 1
                synced_domains.append(domain)
            else:
                failed += 1
                logger.warning(
                    f"【{self.plugin_name}】添加到站点管理失败：{indexer.get('name')} -> {msg}"
                )

        return {
            "added": added,
            "skipped": skipped,
            "failed": failed,
            "synced_domains": synced_domains,
        }

    def get_module(self) -> Dict[str, Any]:
        """Declare search & browse module hooks when plugin is enabled."""
        if not self._enabled:
            return {}
        return {
            "search_torrents": self.search_torrents,
            "async_search_torrents": self.async_search_torrents,
            "refresh_torrents": self.refresh_torrents,
            "async_refresh_torrents": self.async_refresh_torrents,
            "get_search_page_size": lambda site, keyword=None: 100 if site is not None else None,
        }

    async def _async_get_active_plugin_sites(self) -> List[Any]:
        oper = SiteOper()
        if hasattr(oper, "async_list_active"):
            sites = await oper.async_list_active()
        else:
            sites = await asyncio.to_thread(oper.list_active)
        return [
            s
            for s in (sites or [])
            if extract_indexer_id(s) is not None and bool(get_site_attr(s, "is_active", True))
        ]

    @staticmethod
    def _selected_site_ids_from_config(media_type: Optional[MediaType]) -> List[int]:
        key = (
            SystemConfigKey.MusicIndexerSites
            if media_type == MediaType.MUSIC
            else SystemConfigKey.IndexerSites
        )
        raw = SystemConfigOper().get(key)
        return [int(sid) for sid in (raw or []) if str(sid).isdigit()]

    def _cached_indexer_by_id(self) -> Dict[str, Dict[str, Any]]:
        with self._indexers_lock:
            snapshot = list(self._indexers)
        mapping: Dict[str, Dict[str, Any]] = {}
        for idx in snapshot:
            idx_id = extract_indexer_id(idx)
            if idx_id:
                mapping[idx_id] = idx
        return mapping

    async def async_search_torrents(
        self,
        site: Optional[Dict[str, Any]] = None,
        keyword: Optional[str] = None,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0,
    ) -> List[TorrentInfo]:
        """
        Native async search entrypoint bounded by asyncio.Semaphore(6).

        - When `site` is non-empty: searches only that specific Jackett indexer.
        - When `site` is empty ({} / None, V3 global plugin call): reads ContextVar
          search context, filters active「站点管理」sites by ctx.sites (returning []
          immediately if ctx.sites is non-empty and none match), applies single-pass
          Chinese fallback via ctx.mediainfo, and dispatches concurrent Torznab requests.
        """
        if not self._enabled or not self._client or not keyword:
            return []

        ctx = get_current_search_context()
        effective_mtype = mtype
        if effective_mtype is None and ctx is not None:
            if ctx.mediainfo is not None and getattr(ctx.mediainfo, "type", None) is not None:
                effective_mtype = ctx.mediainfo.type
            elif ctx.mtype is not None:
                effective_mtype = ctx.mtype

        music_on = is_music_enabled()
        if effective_mtype == MediaType.MUSIC and not music_on:
            return []

        effective_keyword = resolve_effective_keyword(keyword, ctx)
        if not effective_keyword:
            logger.debug(f"【{self.plugin_name}】非英文关键词且无可用英文/IMDb回退，跳过：{keyword}")
            return []

        categories = get_search_categories(effective_mtype, music_enable=music_on)
        if not categories:
            return []

        cached_by_id = self._cached_indexer_by_id()
        site_meta_by_id: Dict[str, Dict[str, Any]] = {}

        if site:
            if not isinstance(site, dict):
                return []
            idx_id = extract_indexer_id(site)
            if not idx_id:
                return []
            cached_idx = cached_by_id.get(idx_id)
            if cached_idx and not indexer_supports_media_type(
                cached_idx, effective_mtype, music_enable=music_on
            ):
                return []
            site_meta_by_id[idx_id] = {
                "site_id": get_site_attr(site, "id"),
                "site_name": str(get_site_attr(site, "name") or f"{self.plugin_name}-{idx_id}"),
                "site_order": int(get_site_attr(site, "pri") or 0),
                "site_proxy": bool(get_site_attr(site, "proxy", False) or self._proxy),
                "site_downloader": get_site_attr(site, "downloader"),
            }
        else:
            active_sites = await self._async_get_active_plugin_sites()
            if not active_sites:
                logger.debug(f"【{self.plugin_name}】站点管理中无已启用的 Jackett 站点，跳过搜索")
                return []

            if ctx is not None and ctx.sites:
                selected_ids = {int(sid) for sid in ctx.sites if str(sid).isdigit()}
                active_sites = [
                    s for s in active_sites if get_site_attr(s, "id") in selected_ids
                ]
                if not active_sites:
                    logger.debug(f"【{self.plugin_name}】选定站点不含 Jackett 站点，跳过搜索")
                    return []
            else:
                config_ids = self._selected_site_ids_from_config(effective_mtype)
                if config_ids:
                    selected_set = set(config_ids)
                    active_sites = [
                        s for s in active_sites if get_site_attr(s, "id") in selected_set
                    ]
                    if not active_sites:
                        return []

            for db_site in active_sites:
                idx_id = extract_indexer_id(db_site)
                if not idx_id:
                    continue
                cached_idx = cached_by_id.get(idx_id)
                if cached_idx and not indexer_supports_media_type(
                    cached_idx, effective_mtype, music_enable=music_on
                ):
                    continue
                site_meta_by_id[idx_id] = {
                    "site_id": get_site_attr(db_site, "id"),
                    "site_name": str(
                        get_site_attr(db_site, "name") or f"{self.plugin_name}-{idx_id}"
                    ),
                    "site_order": int(get_site_attr(db_site, "pri") or 0),
                    "site_proxy": bool(get_site_attr(db_site, "proxy", False) or self._proxy),
                    "site_downloader": get_site_attr(db_site, "downloader"),
                }

        if not site_meta_by_id:
            return []

        param_variants = self._client.build_search_param_variants(
            keyword=effective_keyword,
            categories=categories,
            mtype=effective_mtype,
            page=page or 0,
            is_browse=False,
        )
        jobs = [
            (idx_id, params)
            for idx_id in site_meta_by_id
            for params in param_variants
        ]

        if effective_keyword != keyword:
            logger.info(
                f"【{self.plugin_name}】中文关键词 '{keyword}' 单次自动回退为 '{effective_keyword}'，"
                f"并发检索 {len(site_meta_by_id)} 个索引器"
            )
        else:
            logger.info(
                f"【{self.plugin_name}】并发检索 {len(site_meta_by_id)} 个索引器，关键词：{effective_keyword}"
            )

        raw_responses = await self._client.async_search_batch(
            jobs,
            concurrency=JackettClient.MAX_CONCURRENCY,
        )

        results: List[TorrentInfo] = []
        seen_by_indexer: Dict[str, set[str]] = {}
        for idx_id, xml_content in raw_responses:
            if not xml_content:
                continue
            meta = site_meta_by_id.get(idx_id)
            if not meta:
                continue
            seen = seen_by_indexer.setdefault(idx_id, set())
            parsed = parse_torznab_xml(
                xml_content=xml_content,
                site_name=meta["site_name"],
                plugin_name=self.plugin_name,
                site_id=meta["site_id"],
                site_order=meta["site_order"],
                site_proxy=meta["site_proxy"],
                site_downloader=meta["site_downloader"],
                music_enable=music_on,
            )
            for torrent in parsed:
                if torrent.enclosure in seen:
                    continue
                seen.add(torrent.enclosure)
                results.append(torrent)

        logger.info(
            f"【{self.plugin_name}】搜索完成：关键词 '{effective_keyword}' 解析出 {len(results)} 个有效结果"
        )
        return results

    def search_torrents(
        self,
        site: Optional[Dict[str, Any]] = None,
        keyword: Optional[str] = None,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0,
    ) -> List[TorrentInfo]:
        """Synchronous wrapper around async_search_torrents."""
        return _run_async_safely(
            self.async_search_torrents(site=site, keyword=keyword, mtype=mtype, page=page)
        )

    async def async_refresh_torrents(
        self,
        site: Dict[str, Any],
        keyword: Optional[str] = None,
        cat: Optional[str] = None,
        page: Optional[int] = 0,
        mtype: Optional[MediaType] = None,
    ) -> List[TorrentInfo]:
        """Async spider-mode latest torrents browse for a single Jackett site."""
        if not self._enabled or not self._client or not isinstance(site, dict):
            return []

        idx_id = extract_indexer_id(site)
        if not idx_id:
            return []

        music_on = is_music_enabled()
        categories = get_search_categories(mtype, music_enable=music_on)
        if not categories:
            return []

        site_name = str(get_site_attr(site, "name") or f"{self.plugin_name}-{idx_id}")
        logger.info(f"【{self.plugin_name}】开始浏览站点最新种子：{site_name}，索引器：{idx_id}")

        params = self._client.build_search_param_variants(
            keyword="",
            categories=categories,
            mtype=mtype,
            page=page or 0,
            is_browse=True,
        )[0]
        xml_content = await self._client.async_search_indexer(idx_id, params)
        if not xml_content:
            return []

        results = parse_torznab_xml(
            xml_content=xml_content,
            site_name=site_name,
            plugin_name=self.plugin_name,
            site_id=get_site_attr(site, "id"),
            site_order=int(get_site_attr(site, "pri") or 0),
            site_proxy=bool(get_site_attr(site, "proxy", False) or self._proxy),
            site_downloader=get_site_attr(site, "downloader"),
            music_enable=music_on,
        )
        logger.info(f"【{self.plugin_name}】浏览完成：{site_name} 获取 {len(results)} 个种子")
        return results

    def refresh_torrents(
        self,
        site: Dict[str, Any],
        keyword: Optional[str] = None,
        cat: Optional[str] = None,
        page: Optional[int] = 0,
        mtype: Optional[MediaType] = None,
    ) -> List[TorrentInfo]:
        """Synchronous wrapper around async_refresh_torrents."""
        return _run_async_safely(
            self.async_refresh_torrents(site=site, keyword=keyword, cat=cat, page=page, mtype=mtype)
        )

    def get_indexers(self) -> List[Dict[str, Any]]:
        """Return sanitized list of synced indexers (never exposes credentials)."""
        music_on = is_music_enabled()
        with self._indexers_lock:
            snapshot = copy.deepcopy(self._indexers)
        filtered: List[Dict[str, Any]] = []
        for item in snapshot:
            item.pop("rss", None)
            item.pop("search", None)
            cat = item.get("category") or {}
            if not music_on and isinstance(cat, dict) and "music" in cat:
                cat = {k: v for k, v in cat.items() if k != "music"}
                if not cat:
                    continue
                item["category"] = cat
            filtered.append(item)
        return filtered

    async def async_api_search(
        self,
        keyword: str,
        indexer_name: Optional[str] = None,
        mtype: Optional[str] = None,
        page: int = 0,
    ) -> List[Dict[str, Any]]:
        """Async search helper for HTTP API, Agent tools, and remote commands."""
        if not self._enabled or not self._client or not keyword:
            return []

        if not is_imdb_id(keyword) and not is_english_keyword(keyword):
            return []

        media_type: Optional[MediaType] = None
        if mtype:
            lower = mtype.strip().lower()
            if lower == "movie":
                media_type = MediaType.MOVIE
            elif lower == "tv":
                media_type = MediaType.TV
            elif lower == "music":
                media_type = MediaType.MUSIC

        music_on = is_music_enabled()
        if media_type == MediaType.MUSIC and not music_on:
            return []

        categories = get_search_categories(media_type, music_enable=music_on)
        if not categories:
            return []

        with self._indexers_lock:
            indexers = list(self._indexers)

        target_map: Dict[str, str] = {}
        if indexer_name:
            target_id = indexer_name.strip()
            for idx in indexers:
                if extract_indexer_id(idx) == target_id:
                    target_map[target_id] = str(idx.get("name") or f"{self.plugin_name}-{target_id}")
                    break
            if not target_map:
                target_map[target_id] = f"{self.plugin_name}-{target_id}"
        else:
            for idx in indexers:
                idx_id = extract_indexer_id(idx)
                if not idx_id:
                    continue
                if not indexer_supports_media_type(idx, media_type, music_enable=music_on):
                    continue
                target_map[idx_id] = str(idx.get("name") or f"{self.plugin_name}-{idx_id}")

        if not target_map:
            return []

        param_variants = self._client.build_search_param_variants(
            keyword=keyword,
            categories=categories,
            mtype=media_type,
            page=page,
            is_browse=False,
        )
        jobs = [
            (idx_id, params)
            for idx_id in target_map
            for params in param_variants
        ]
        raw_responses = await self._client.async_search_batch(
            jobs,
            concurrency=JackettClient.MAX_CONCURRENCY,
        )

        torrents: List[TorrentInfo] = []
        seen_by_indexer: Dict[str, set[str]] = {}
        for idx_id, xml_content in raw_responses:
            if not xml_content or idx_id not in target_map:
                continue
            seen = seen_by_indexer.setdefault(idx_id, set())
            parsed = parse_torznab_xml(
                xml_content=xml_content,
                site_name=target_map[idx_id],
                plugin_name=self.plugin_name,
                site_proxy=self._proxy,
                music_enable=music_on,
            )
            for torrent in parsed:
                if torrent.enclosure in seen:
                    continue
                seen.add(torrent.enclosure)
                torrents.append(torrent)

        return [torrent_to_dict(t) for t in torrents]

    def api_search(
        self,
        keyword: str,
        indexer_name: Optional[str] = None,
        mtype: Optional[str] = None,
        page: int = 0,
    ) -> List[Dict[str, Any]]:
        """Sync search wrapper preserved for compatibility."""
        return _run_async_safely(
            self.async_api_search(
                keyword=keyword,
                indexer_name=indexer_name,
                mtype=mtype,
                page=page,
            )
        )

    def get_form(self) -> Tuple[Optional[List[dict]], Dict[str, Any]]:
        """Return None in Vue Federation mode or Vuetify form schema fallback."""
        default_config = {
            "enabled": False,
            "host": "",
            "api_key": "",
            "proxy": False,
            "cron": "0 0 */12 * *",
            "onlyonce": False,
        }
        mode, _ = self.get_render_mode()
        if mode == "vue":
            return None, default_config

        form = [
            {
                "component": "VForm",
                "content": [
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VSwitch",
                                        "props": {
                                            "model": "enabled",
                                            "label": "启用插件",
                                            "hint": "开启后将使用Jackett进行搜索",
                                            "persistent-hint": True,
                                        },
                                    }
                                ],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VSwitch",
                                        "props": {
                                            "model": "onlyonce",
                                            "label": "立即运行一次",
                                            "hint": "保存后触发一次索引器同步",
                                            "persistent-hint": True,
                                        },
                                    }
                                ],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VTextField",
                                        "props": {
                                            "model": "host",
                                            "label": "服务器地址",
                                            "placeholder": "http://127.0.0.1:9117",
                                            "hint": "Jackett服务器地址，如：http://127.0.0.1:9117",
                                            "persistent-hint": True,
                                        },
                                    }
                                ],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VTextField",
                                        "props": {
                                            "model": "api_key",
                                            "label": "API密钥",
                                            "hint": "在Jackett右上角获取API密钥",
                                            "persistent-hint": True,
                                            "type": "password",
                                        },
                                    }
                                ],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VTextField",
                                        "props": {
                                            "model": "cron",
                                            "label": "同步周期",
                                            "placeholder": "0 0 */12 * *",
                                            "hint": "Cron表达式，默认每12小时同步一次索引器",
                                            "persistent-hint": True,
                                        },
                                    }
                                ],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [
                                    {
                                        "component": "VSwitch",
                                        "props": {
                                            "model": "proxy",
                                            "label": "使用代理",
                                            "hint": "访问Jackett时使用系统代理",
                                            "persistent-hint": True,
                                        },
                                    }
                                ],
                            },
                        ],
                    },
                ],
            }
        ]
        return form, default_config

    def get_page(self) -> Optional[List[dict]]:
        """Return None in Vue Federation mode or sanitized Vuetify fallback page."""
        mode, _ = self.get_render_mode()
        if mode == "vue":
            return None

        status_info = [
            f"状态：{'运行中' if self._enabled else '已停用'}",
            f"索引器数量：{len(self._indexers)}",
        ]
        if self._last_update:
            status_info.insert(1, f"最后同步：{self._last_update.strftime('%Y-%m-%d %H:%M:%S')}")

        header_row = {
            "component": "VRow",
            "props": {"class": "font-weight-bold text-caption align-center py-1 px-2"},
            "content": [
                {"component": "VCol", "props": {"cols": 5}, "content": [{"component": "span", "text": "索引器名称"}]},
                {"component": "VCol", "props": {"cols": 2}, "content": [{"component": "span", "text": "隐私类型"}]},
                {"component": "VCol", "props": {"cols": 3}, "content": [{"component": "span", "text": "站点domain"}]},
                {"component": "VCol", "props": {"cols": 2}, "content": [{"component": "span", "text": "RSS状态"}]},
            ],
        }

        data_rows = []
        prefix = f"{self.plugin_name}-"
        for idx in self.get_indexers():
            privacy = str(idx.get("privacy", "private")).lower()
            privacy_text = "半私有" if privacy in {"semi-public", "semiprivate"} else "私有"
            display_name = str(idx.get("name") or "Unknown")
            if display_name.startswith(prefix):
                display_name = display_name[len(prefix) :]

            data_rows.append(
                {
                    "component": "VRow",
                    "props": {"class": "text-caption align-center py-1 px-2"},
                    "content": [
                        {
                            "component": "VCol",
                            "props": {"cols": 5, "class": "text-truncate"},
                            "content": [{"component": "span", "text": display_name}],
                        },
                        {
                            "component": "VCol",
                            "props": {"cols": 2},
                            "content": [{"component": "span", "text": privacy_text}],
                        },
                        {
                            "component": "VCol",
                            "props": {"cols": 3, "class": "text-truncate"},
                            "content": [{"component": "span", "text": idx.get("domain", "N/A")}],
                        },
                        {
                            "component": "VCol",
                            "props": {"cols": 2},
                            "content": [{"component": "span", "text": "受保护(API获取)"}],
                        },
                    ],
                }
            )

        return [
            {
                "component": "VRow",
                "content": [
                    {
                        "component": "VCol",
                        "props": {"cols": 12},
                        "content": [
                            {
                                "component": "VAlert",
                                "props": {
                                    "type": "success" if self._enabled else "info",
                                    "variant": "tonal",
                                    "text": " | ".join(status_info),
                                },
                            }
                        ],
                    }
                ],
            },
            {
                "component": "VRow",
                "content": [
                    {
                        "component": "VCol",
                        "props": {"cols": 12},
                        "content": [
                            {
                                "component": "VCard",
                                "props": {"class": "pa-0"},
                                "content": [
                                    {
                                        "component": "VCardText",
                                        "props": {"class": "pa-2"},
                                        "content": [
                                            {
                                                "component": "div",
                                                "props": {"style": "max-height:30rem; overflow-y:auto"},
                                                "content": [header_row] + data_rows,
                                            }
                                        ],
                                    }
                                ],
                            }
                        ],
                    }
                ],
            },
        ]

    def get_api(self) -> List[Dict[str, Any]]:
        """Declare V3 plugin REST API routes."""
        return self._api_adapter.get_routes()

    def get_command(self) -> List[Dict[str, Any]]:
        """Register remote messaging commands."""
        return [
            {
                "cmd": "/jackett_search",
                "event": EventType.PluginAction,
                "desc": "Jackett搜索",
                "category": "索引器",
                "data": {"action": "jackett_search"},
            },
            {
                "cmd": "/jackett_sites",
                "event": EventType.PluginAction,
                "desc": "Jackett站点列表",
                "category": "索引器",
                "data": {"action": "jackett_sites"},
            },
        ]

    @eventmanager.register(EventType.PluginAction)
    def command_action(self, event: Event) -> None:
        """Handle remote /jackett_search and /jackett_sites commands."""
        if not self._enabled or not event:
            return
        event_data = event.event_data
        if not event_data:
            return

        action = event_data.get("action")
        if action not in ("jackett_search", "jackett_sites"):
            return

        channel = event_data.get("channel")
        user = event_data.get("user")

        if action == "jackett_sites":
            self._handle_sites_command(channel, user)
            return

        args = str(event_data.get("args") or "").strip()
        if not args:
            self.post_message(
                channel=channel,
                title="❌ Jackett搜索失败",
                text=(
                    "请提供搜索关键词\n\n"
                    "用法：/jackett_search 关键词 [分类] [索引器名称]\n"
                    "分类：movie、tv 或 music\n"
                    "示例：/jackett_search The Matrix movie iptorrents"
                ),
                userid=user,
            )
            return

        parts = args.split()
        mtype: Optional[str] = None
        indexer_name: Optional[str] = None

        known_ids = {
            extract_indexer_id(idx)
            for idx in self.get_indexers()
            if extract_indexer_id(idx)
        }
        if len(parts) > 1 and parts[-1] in known_ids:
            indexer_name = parts.pop()
        if len(parts) > 1 and parts[-1].lower() in ("movie", "tv", "music"):
            mtype = parts.pop().lower()
        elif len(parts) >= 3 and parts[-2].lower() in ("movie", "tv", "music"):
            indexer_name = parts.pop()
            mtype = parts.pop().lower()

        keyword = " ".join(parts)

        search_info = f"关键词：{keyword}"
        if mtype:
            search_info += f"\n分类：{mtype}"
        if indexer_name:
            search_info += f"\n索引器：{indexer_name}"

        self.post_message(
            channel=channel,
            title="🔍 Jackett搜索中...",
            text=search_info,
            userid=user,
        )

        try:
            results = self.api_search(
                keyword=keyword,
                indexer_name=indexer_name,
                mtype=mtype,
                page=0,
            )
            if not results:
                self.post_message(
                    channel=channel,
                    title="📭 未找到结果",
                    text=f"关键词：{keyword}\n未搜索到任何种子",
                    userid=user,
                )
                return

            max_display = 10
            result_text = f"找到 {len(results)} 条结果，显示前 {min(len(results), max_display)} 条：\n\n"
            for idx, torrent in enumerate(results[:max_display], 1):
                size_gb = torrent["size"] / (1024**3) if torrent["size"] > 0 else 0
                promo = []
                if torrent["downloadvolumefactor"] == 0.0:
                    promo.append("🆓")
                elif torrent["downloadvolumefactor"] == 0.5:
                    promo.append("50%")
                if torrent["uploadvolumefactor"] == 2.0:
                    promo.append("2xUp")

                result_text += (
                    f"{idx}. {torrent['title']}\n"
                    f"   大小: {size_gb:.2f}GB | 做种: {torrent['seeders']} | 下载: {torrent['peers']}\n"
                    f"   站点: {torrent['site_name']}"
                )
                if torrent.get("grabs"):
                    result_text += f" | 完成: {torrent['grabs']}"
                result_text += "\n"
                if promo:
                    result_text += f"   促销: {' '.join(promo)}\n"
                result_text += "\n"

            self.post_message(
                channel=channel,
                title="✅ Jackett搜索完成",
                text=result_text.strip(),
                userid=user,
            )
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】远程搜索失败：{sanitize_url(exc, self._api_key)}"
            )
            self.post_message(
                channel=channel,
                title="❌ Jackett搜索失败",
                text=f"搜索过程中发生错误：{sanitize_url(exc, self._api_key)}",
                userid=user,
            )

    def _handle_sites_command(self, channel: Any, user: Any) -> None:
        try:
            indexers = self.get_indexers()
            if not indexers:
                self.post_message(
                    channel=channel,
                    title="📋 Jackett站点列表",
                    text="当前没有已同步的索引器\n请先配置并启用插件",
                    userid=user,
                )
                return

            total = len(indexers)
            private_count = sum(
                1
                for idx in indexers
                if str(idx.get("privacy", "")).lower() not in {"public", "semi-public", "semiprivate"}
            )
            semi_private_count = sum(
                1
                for idx in indexers
                if str(idx.get("privacy", "")).lower() in {"semi-public", "semiprivate"}
            )
            sites_text = f"共 {total} 个索引器（私有:{private_count} | 半私有:{semi_private_count}）\n\n"
            prefix = f"{self.plugin_name}-"
            for idx, indexer in enumerate(indexers, 1):
                privacy = str(indexer.get("privacy", "private")).lower()
                icon = "🔓" if privacy in {"semi-public", "semiprivate"} else "🔒"
                name = str(indexer.get("name") or "Unknown")
                if name.startswith(prefix):
                    name = name[len(prefix) :]
                sites_text += f"{idx}. {icon} {name}\n"

            self.post_message(
                channel=channel,
                title="📋 Jackett站点列表",
                text=sites_text.strip(),
                userid=user,
            )
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】获取站点列表失败：{sanitize_url(exc, self._api_key)}"
            )
            self.post_message(
                channel=channel,
                title="❌ 获取站点列表失败",
                text=f"发生错误：{sanitize_url(exc, self._api_key)}",
                userid=user,
            )

    def get_agent_tools(self) -> List[Type]:
        """Return AI agent tool classes."""
        return [SearchTorrentsTool, ListIndexersTool]
