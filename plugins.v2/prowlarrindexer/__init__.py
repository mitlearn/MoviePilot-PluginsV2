# -*- coding: utf-8 -*-
"""
ProwlarrIndexer Plugin for MoviePilot

This plugin integrates Prowlarr indexer search functionality into MoviePilot.
It allows searching across all indexers configured in Prowlarr through a unified interface.

Version: 1.8.0
Author: Claude
"""

import copy
import re
import traceback
import threading
from typing import List, Dict, Optional, Any, Tuple, Callable, Type
from datetime import datetime, timedelta
from urllib.parse import urlencode, urlparse
import unicodedata

from apscheduler.schedulers.background import BackgroundScheduler
from apscheduler.triggers.cron import CronTrigger

from app.core.context import MediaInfo, TorrentInfo
from app.core.event import eventmanager, Event
from app.core.metainfo import MetaInfo
from app.helper.sites import SitesHelper
from app.log import logger
from app.plugins import _PluginBase
from app.schemas.types import MediaType, EventType
from app.utils.http import RequestUtils
from app.utils.string import StringUtils


_SENSITIVE_QUERY_RE = re.compile(
    r'([?&](?:api_?key|x-api-key)=)[^&\s\'"}\])]+',
    re.IGNORECASE,
)
_SENSITIVE_BARE_KV_RE = re.compile(
    r'(\b(?:api_?key|x-api-key)=)[^&\s\'"}\])]+',
    re.IGNORECASE,
)
_SENSITIVE_HEADER_RE = re.compile(
    r'((?:["\']?)(?:api_?key|x-api-key)(?:["\']?)[ \t]*:[ \t]*["\']?)([^"\'\s,}\])]+)',
    re.IGNORECASE,
)
_SENSITIVE_TUPLE_RE = re.compile(
    r'(\(\s*["\'](?:api_?key|x-api-key)["\']\s*,\s*["\'])([^"\']+)(["\']\s*\))',
    re.IGNORECASE,
)


def sanitize_url(text: str) -> str:
    """Mask apikey, api_key, and X-Api-Key query parameters, headers, and tuples in logs/errors."""
    if text is None:
        return ""
    if not isinstance(text, str):
        text = str(text)
    masked = _SENSITIVE_QUERY_RE.sub(r"\1***", text)
    masked = _SENSITIVE_BARE_KV_RE.sub(r"\1***", masked)
    masked = _SENSITIVE_HEADER_RE.sub(r"\1***", masked)
    masked = _SENSITIVE_TUPLE_RE.sub(r"\1***\3", masked)
    return masked


from .agenttool import SearchTorrentsTool, ListIndexersTool


class ProwlarrIndexer(_PluginBase):
    """
    Prowlarr Indexer Plugin

    Provides torrent search functionality through Prowlarr API.
    Registers all configured Prowlarr indexers as MoviePilot sites.
    """

    # Plugin metadata
    plugin_name = "Prowlarr索引器"
    plugin_desc = "集成Prowlarr索引器搜索，支持多站点统一搜索。仅索引私有和半公开站点。"
    plugin_icon = "Prowlarr.png"
    plugin_version = "1.8.0"
    plugin_author = "Claude"
    author_url = "https://github.com/mitlearn/MoviePilot-PluginsV2"
    plugin_config_prefix = "prowlarrindexer_"
    plugin_order = 15
    auth_level = 2

    # Private attributes
    _enabled: bool = False
    _host: str = ""
    _api_key: str = ""
    _proxy: bool = False
    _cron: str = "0 0 */12 * *"  # Sync indexers every 12 hours
    _onlyonce: bool = False
    _indexers: List[Dict[str, Any]] = []
    _scheduler: Optional[BackgroundScheduler] = None
    _sites_helper: Optional[SitesHelper] = None
    _last_update: Optional[datetime] = None
    # 搜索链补丁：保存被替换的原始方法
    _original_search_all: Optional[Callable] = None
    _original_async_search_all: Optional[Callable] = None
    _indexers_lock = threading.RLock()

    # Domain identifier for indexer (matching reference implementation pattern)
    # Format: plugin_name.author
    PROWLARR_DOMAIN_PREFIX = "prowlarr_indexer."
    PROWLARR_DOMAIN = "prowlarr_indexer.claude"

    @staticmethod
    def _sanitize_url(text: str) -> str:
        return sanitize_url(text)

    def _mask_sensitive(self, text: Any) -> str:
        """Mask sensitive URL query keys/headers and raw API key from logs/errors."""
        masked = sanitize_url("" if text is None else str(text))
        if self._api_key and len(self._api_key) >= 4:
            masked = masked.replace(self._api_key, "***")
        return masked

    @classmethod
    def _extract_indexer_id(cls, site: Dict[str, Any]) -> Optional[int]:
        """Deterministically extract numeric Prowlarr indexer ID from site metadata or domain."""
        if not isinstance(site, dict):
            return None
        raw_id = site.get("indexer_id")
        if raw_id is not None and raw_id != "":
            if isinstance(raw_id, int) and not isinstance(raw_id, bool):
                return raw_id
            raw_str = str(raw_id).strip()
            if raw_str.isdigit():
                return int(raw_str)

        domain = str(site.get("domain", "") or "").strip()
        if not domain:
            return None
        domain_clean = re.sub(r"^https?://", "", domain, flags=re.IGNORECASE).split("/", 1)[0]
        if not domain_clean.startswith(cls.PROWLARR_DOMAIN_PREFIX):
            return None
        indexer_id_str = domain_clean[len(cls.PROWLARR_DOMAIN_PREFIX):]
        if not indexer_id_str or not indexer_id_str.isdigit():
            return None
        return int(indexer_id_str)

    def init_plugin(self, config: dict = None):
        """
        Initialize the plugin with user configuration.

        Args:
            config: Configuration dictionary from user settings
        """
        logger.info(f"【{self.plugin_name}】开始初始化插件")

        # Stop existing services
        self.stop_service()

        # Load configuration
        if config:
            self._enabled = config.get("enabled", False)
            self._host = config.get("host", "").rstrip("/")
            self._api_key = config.get("api_key", "")
            self._proxy = config.get("proxy", False)
            self._cron = config.get("cron", "0 0 */12 * *")
            self._onlyonce = config.get("onlyonce", False)
            safe_config = {
                k: ("***" if k in ("api_key", "apikey") and v else v)
                for k, v in config.items()
            } if isinstance(config, dict) else config
            logger.debug(f"【{self.plugin_name}】收到配置：{self._mask_sensitive(safe_config)}")
        else:
            logger.debug(f"【{self.plugin_name}】收到配置：None")

        # Validate configuration
        if not self._enabled:
            logger.info(f"【{self.plugin_name}】插件未启用")
            return

        if not self._host or not self._api_key:
            logger.error(f"【{self.plugin_name}】配置错误：缺少服务器地址或API密钥")
            return

        # Validate host format
        parsed_host = urlparse(self._host)
        if parsed_host.scheme not in ("http", "https") or not parsed_host.netloc:
            logger.error(f"【{self.plugin_name}】配置错误：服务器地址必须以 http:// 或 https:// 开头")
            return

        # Initialize sites helper
        self._sites_helper = SitesHelper()

        # Setup scheduler for periodic sync
        if self._cron:
            try:
                self._scheduler = BackgroundScheduler(timezone="Asia/Shanghai")
                self._scheduler.add_job(
                    func=self._sync_indexers,
                    trigger=CronTrigger.from_crontab(self._cron),
                    name=f"{self.plugin_name}定时同步"
                )
                self._scheduler.start()
                logger.info(f"【{self.plugin_name}】定时同步任务已启动，周期：{self._cron}")
            except (ValueError, TypeError) as e:
                logger.error(f"【{self.plugin_name}】定时任务创建失败：{self._mask_sensitive(e)}")

        # Handle run once flag
        if self._onlyonce:
            self._onlyonce = False
            self.update_config({
                **config,
                "onlyonce": False
            })
            logger.info(f"【{self.plugin_name}】立即运行完成，已关闭立即运行标志")

        # Fetch and register indexers
        if not self._indexers:
            logger.info(f"【{self.plugin_name}】开始获取索引器...")
            self._fetch_and_build_indexers()

        # Register indexers to site management (following official CustomIndexer pattern)
        # add_indexer will overwrite existing indexers with same domain
        with self._indexers_lock:
            indexers = list(self._indexers)
        for indexer in indexers:
            domain = indexer.get("domain", "")
            self._sites_helper.add_indexer(domain, indexer)
            logger.debug(f"【{self.plugin_name}】注册到站点管理：{indexer.get('name')} (domain: {domain})")

        logger.info(f"【{self.plugin_name}】插件初始化完成，共注册 {len(indexers)} 个索引器")

        # 应用搜索链补丁：媒体搜索时对中文关键词自动回退英文标题
        self._apply_search_patch()

    def _fetch_and_build_indexers(self) -> bool:
        """
        Fetch indexers from Prowlarr and build indexer dictionaries.

        Returns:
            True if successful, False otherwise
        """
        try:
            indexers = self._get_indexers_from_prowlarr()
            if not indexers:
                logger.warning(f"【{self.plugin_name}】未获取到索引器列表")
                return False

            # Build a complete replacement before publishing it to search threads.
            current_indexers = []
            filtered_count = 0
            xxx_filtered_count = 0
            for indexer_data in indexers:
                try:
                    indexer_dict, is_xxx_only = self._build_indexer_dict(indexer_data)

                    # A failed/empty category lookup must not register a catch-all site.
                    if not indexer_dict.get("category"):
                        logger.warning(f"【{self.plugin_name}】跳过无有效分类的索引器：{indexer_dict.get('name', 'Unknown')}")
                        continue

                    # 过滤掉公开站点，保留私有和半公开站点
                    if indexer_dict.get("public", False):
                        logger.info(f"【{self.plugin_name}】过滤公开站点：{indexer_dict.get('name', 'Unknown')}")
                        filtered_count += 1
                        continue

                    # 过滤掉只有XXX分类的索引器
                    if is_xxx_only:
                        logger.debug(f"【{self.plugin_name}】过滤仅XXX分类站点：{indexer_dict.get('name', 'Unknown')}")
                        xxx_filtered_count += 1
                        continue

                    current_indexers.append(indexer_dict)
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】构建索引器失败：{self._mask_sensitive(e)}")
                    continue

            with self._indexers_lock:
                self._indexers = current_indexers
            logger.info(f"【{self.plugin_name}】成功获取 {len(current_indexers)} 个索引器（私有+半公开），过滤掉 {filtered_count} 个公开站点，{xxx_filtered_count} 个XXX专属站点")
            return True

        except Exception as e:
            logger.error(f"【{self.plugin_name}】获取索引器异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
            return False

    def _sync_indexers(self) -> bool:
        """
        Periodic sync: fetch indexers and register new ones.

        Returns:
            True if sync successful, False otherwise
        """
        try:
            # Fetch indexers from Prowlarr
            if not self._fetch_and_build_indexers():
                logger.warning(f"【{self.plugin_name}】索引器同步失败")
                return False

            # Register indexers to site management
            registered_count = 0
            with self._indexers_lock:
                indexers = list(self._indexers)
            for indexer in indexers:
                domain = indexer.get("domain", "")
                site_info = self._sites_helper.get_indexer(domain)
                if not site_info:
                    new_indexer = copy.deepcopy(indexer)
                    self._sites_helper.add_indexer(domain, new_indexer)
                    logger.info(f"【{self.plugin_name}】成功添加到站点管理：{indexer.get('name')} (domain: {domain})")
                    registered_count += 1

            self._last_update = datetime.now()
            logger.info(f"【{self.plugin_name}】索引器同步完成，总计 {len(indexers)} 个，新增 {registered_count} 个")
            return True

        except Exception as e:
            logger.error(f"【{self.plugin_name}】同步索引器异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
            return False

    def _get_indexers_from_prowlarr(self) -> List[Dict[str, Any]]:
        """
        Fetch indexer list from Prowlarr API.

        需求一：只获取已启用且已认证的索引器

        Returns:
            List of indexer dictionaries from Prowlarr API
        """
        try:
            url = f"{self._host}/api/v1/indexer"
            headers = {
                "X-Api-Key": self._api_key,
                "Content-Type": "application/json",
                "Accept": "application/json"
            }

            logger.debug(f"【{self.plugin_name}】正在获取索引器列表：{self._mask_sensitive(url)}")

            response = RequestUtils(
                headers=headers,
                proxies=self._proxy
            ).get_res(url, timeout=30)

            if not response:
                logger.error(f"【{self.plugin_name}】API请求失败：无响应")
                return []

            if response.status_code != 200:
                logger.error(f"【{self.plugin_name}】API请求失败：HTTP {response.status_code}")
                logger.debug(f"【{self.plugin_name}】响应内容：{self._mask_sensitive(response.text)}")
                return []

            try:
                indexers = response.json()
            except Exception as e:
                logger.error(f"【{self.plugin_name}】解析JSON失败：{self._mask_sensitive(e)}")
                logger.debug(f"【{self.plugin_name}】响应内容：{self._mask_sensitive(response.text[:500])}")
                return []

            if not isinstance(indexers, list):
                logger.error(f"【{self.plugin_name}】API返回格式错误：期望列表，得到 {type(indexers)}")
                return []

            # 需求一：只获取已启用的索引器（表示已在Prowlarr中认证配置）
            enabled_indexers = [idx for idx in indexers if idx.get("enable", False)]
            logger.info(f"【{self.plugin_name}】获取到 {len(enabled_indexers)} 个已启用的索引器（总计 {len(indexers)} 个）")

            # Debug log first few indexers
            for idx in enabled_indexers[:3]:
                privacy = idx.get("privacy", "private")
                privacy_str = {"public": "公开", "private": "私有", "semiPrivate": "半私有"}.get(privacy, f"未知({privacy})")
                logger.debug(f"【{self.plugin_name}】索引器示例：id={idx.get('id')}, name={idx.get('name')}, 类型={privacy_str}")

            return enabled_indexers

        except Exception as e:
            logger.error(f"【{self.plugin_name}】获取索引器列表异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
            return []

    def _get_indexer_categories(self, indexer_name: int) -> Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool]:
        """
        Get indexer categories from Prowlarr API and convert to MoviePilot format.

        Args:
            indexer_name: Prowlarr indexer ID

        Returns:
            Tuple of (Category dictionary in MoviePilot format or None, is_xxx_only)
        """
        try:
            # Get indexer capabilities from Prowlarr API
            url = f"{self._host}/api/v1/indexer/{indexer_name}"
            headers = {
                "X-Api-Key": self._api_key,
                "Content-Type": "application/json",
                "Accept": "application/json"
            }

            response = RequestUtils(
                headers=headers,
                proxies=self._proxy
            ).get_res(url, timeout=15)

            if not response or response.status_code != 200:
                logger.debug(f"【{self.plugin_name}】无法获取索引器 {indexer_name} 的分类信息")
                return None, False

            try:
                indexer_detail = response.json()
            except Exception as e:
                logger.debug(f"【{self.plugin_name}】解析索引器 {indexer_name} 详细信息失败：{self._mask_sensitive(e)}")
                return None, False

            # Get capabilities -> categories
            capabilities = indexer_detail.get("capabilities", {})
            if not capabilities:
                return None, False

            categories = capabilities.get("categories", [])
            if not categories:
                return None, False

            # Convert Prowlarr categories to MoviePilot format
            # Torznab categories: 2000=Movies, 5000=TV, 6000=XXX, etc.
            category_map = {
                "movie": [],
                "tv": []
            }

            # Track all top-level categories to detect XXX-only indexers
            top_level_categories = set()

            for cat in categories:
                if not isinstance(cat, dict):
                    continue

                cat_id = cat.get("id")
                cat_name = cat.get("name", "")

                if not cat_id:
                    continue

                try:
                    cat_num = int(cat_id)
                    top_level = (cat_num // 1000) * 1000
                    top_level_categories.add(top_level)

                    # Build category entry
                    cat_entry = {
                        "id": cat_id,
                        "cat": cat_name,
                        "desc": cat_name
                    }

                    # Map to movie or tv based on top-level category
                    if top_level == 2000:  # Movies
                        category_map["movie"].append(cat_entry)
                    elif top_level == 5000:  # TV
                        category_map["tv"].append(cat_entry)
                    # Skip 6000 (XXX) and other categories

                except (ValueError, TypeError):
                    continue

            # Check if indexer is XXX-only (has 6000 but no other useful categories)
            # Only filter pure XXX sites, keep Music/Audio/etc sites
            has_xxx = 6000 in top_level_categories
            has_other_content = any(cat in top_level_categories for cat in [2000, 5000, 3000, 4000, 1000, 7000, 8000])

            is_xxx_only = has_xxx and not has_other_content

            if is_xxx_only:
                logger.debug(f"【{self.plugin_name}】索引器 {indexer_name} 仅包含XXX分类，顶层分类：{sorted(top_level_categories)}")
                return None, True

            # If indexer has no movie/tv categories, still allow it (might be Music, Audio, etc.)
            # Just don't add movie/tv category info
            if not category_map["movie"] and not category_map["tv"]:
                logger.debug(f"【{self.plugin_name}】索引器 {indexer_name} 无电影/电视分类（可能是音乐/其他类型站点），顶层分类：{sorted(top_level_categories)}")
                # Return None for category but False for is_xxx_only (allow the indexer)
                return None, False

            # Remove empty categories
            result = {}
            if category_map["movie"]:
                result["movie"] = category_map["movie"]
            if category_map["tv"]:
                result["tv"] = category_map["tv"]

            if result:
                logger.debug(f"【{self.plugin_name}】索引器 {indexer_name} 分类：movie={len(result.get('movie', []))}, tv={len(result.get('tv', []))}")

            return (result if result else None), False

        except Exception as e:
            logger.debug(f"【{self.plugin_name}】获取索引器 {indexer_name} 分类信息异常：{self._mask_sensitive(e)}")
            return None, False

    def _build_indexer_dict(self, indexer: Dict[str, Any]) -> Tuple[Dict[str, Any], bool]:
        """
        Build MoviePilot indexer dictionary from Prowlarr indexer data.

        Args:
            indexer: Prowlarr indexer dictionary

        Returns:
            Tuple of (MoviePilot compatible indexer dictionary, is_xxx_only)
        """
        indexer_name = indexer.get("id")
        indexer_title = indexer.get("name", str(indexer_name))

        # Build deterministic domain identifier: "prowlarr_indexer.{indexer_name}"
        domain = f"{self.PROWLARR_DOMAIN_PREFIX}{indexer_name}"

        # Detect if indexer is public or private
        # Prowlarr privacy: "public" = 公开, "private" = 私有, "semiPrivate" = 半私有
        # 只过滤公开站点，保留私有和半公开站点
        privacy = indexer.get("privacy", "private")
        is_public = (privacy == "public")  # "public"=公开

        # Log privacy detection and domain generation
        privacy_str = {"public": "公开", "private": "私有", "semiPrivate": "半私有"}.get(privacy, f"未知({privacy})")
        logger.debug(f"【{self.plugin_name}】索引器 {indexer_title} 隐私级别：{privacy_str} (privacy={privacy})")
        logger.debug(f"【{self.plugin_name}】生成domain：{domain}，indexer_name={indexer_name} (类型：{type(indexer_name).__name__})")

        # Get category information from indexer and check if XXX-only
        category, is_xxx_only = self._get_indexer_categories(indexer_name)

        # Build RSS URL (Prowlarr Torznab/Newznab endpoint with empty query = latest items)
        rss_url = self._build_rss_url(indexer_id=indexer_name, category=category)

        # Build indexer dictionary (matching ProwlarrExtend reference implementation)
        indexer_dict = {
            "id": f"{self.plugin_name}-{indexer_title}",
            "name": f"{self.plugin_name}-{indexer_title}",
            "indexer_id": indexer_name,
            "url": f"{self._host.rstrip('/')}/api/v1/indexer/{indexer_name}",
            "domain": domain,
            "public": is_public,
            "privacy": privacy,  # 存储原始隐私类型
            "proxy": False,
            "rss": rss_url,  # Torznab RSS endpoint for latest torrents
        }

        # Add category if available
        if category:
            indexer_dict["category"] = category

        return indexer_dict, is_xxx_only

    def _build_rss_url(self, indexer_id: int, category: Optional[Dict[str, List[Dict[str, Any]]]] = None) -> str:
        """
        Build Prowlarr Torznab/Newznab RSS URL for a specific indexer.

        An empty query (q=) returns the latest items, functioning as an RSS feed.
        The apikey is embedded in the URL as a query parameter so RssHelper can
        fetch the feed without additional authentication headers.

        Args:
            indexer_id: Prowlarr indexer ID
            category: Category dict from _get_indexer_categories (may be None)

        Returns:
            Prowlarr Newznab RSS URL string
        """
        # Determine Torznab categories based on indexer capabilities
        cat_ids = []
        if category:
            if category.get("movie"):
                cat_ids.append("2000")
            if category.get("tv"):
                cat_ids.append("5000")
        if not cat_ids:
            # Default: fetch both movies and TV
            cat_ids = ["2000", "5000"]

        params = [
            ("t", "search"),
            ("apikey", self._api_key),
            ("q", ""),
            ("cat", ",".join(cat_ids)),
            ("limit", 30),
        ]
        query_string = urlencode(params)
        return f"{self._host.rstrip('/')}/api/v1/indexer/{indexer_id}/newznab?{query_string}"

    # ------------------------------------------------------------------ #
    #  搜索链补丁：支持中文媒体搜索时对英文索引器使用英文标题回退
    # ------------------------------------------------------------------ #

    def _apply_search_patch(self):
        """
        向 SearchChain._SearchChain__search_all_sites 注入补丁。
        当搜索关键词为中文且 mediainfo 含英文标题时，对本插件自己的索引器
        额外使用英文标题发起一次补充搜索，解决 Prowlarr 无法处理中文关键词的问题。
        """
        try:
            from app.chain.search import SearchChain
        except ImportError:
            logger.warning(f"【{self.plugin_name}】无法导入 SearchChain，跳过搜索链补丁")
            return

        marker = f"_en_fallback_{self.plugin_config_prefix}"

        # 避免重复注入
        if getattr(SearchChain._SearchChain__search_all_sites, marker, False):
            logger.debug(f"【{self.plugin_name}】搜索链补丁已存在，跳过")
            return

        plugin_ref = self
        prev_sync = SearchChain._SearchChain__search_all_sites
        prev_async = SearchChain._SearchChain__async_search_all_sites
        self._original_search_all = prev_sync
        self._original_async_search_all = prev_async

        def patched_sync(chain_self, keyword, mediainfo=None, sites=None, page=0, area="title"):
            results = list(prev_sync(chain_self, keyword, mediainfo, sites, page, area) or [])
            if not plugin_ref._enabled or not plugin_ref._indexers:
                return results
            if not mediainfo or not keyword or area == "imdbid":
                return results
            if not StringUtils.is_chinese(keyword):
                return results
            en_keyword = plugin_ref._get_en_keyword(mediainfo)
            if not en_keyword:
                logger.debug(f"【{plugin_ref.plugin_name}】中文关键词 '{keyword}' 无可用英文标题，跳过补充搜索")
                return results
            logger.info(f"【{plugin_ref.plugin_name}】检测到中文关键词，对本插件索引器补充搜索英文标题：{en_keyword}")
            extra = plugin_ref._extra_search_sync(chain_self, en_keyword, mediainfo, sites, page)
            if extra:
                results.extend(extra)
            return results

        async def patched_async(chain_self, keyword, mediainfo=None, sites=None, page=0, area="title"):
            results = list(await prev_async(chain_self, keyword, mediainfo, sites, page, area) or [])
            if not plugin_ref._enabled or not plugin_ref._indexers:
                return results
            if not mediainfo or not keyword or area == "imdbid":
                return results
            if not StringUtils.is_chinese(keyword):
                return results
            en_keyword = plugin_ref._get_en_keyword(mediainfo)
            if not en_keyword:
                logger.debug(f"【{plugin_ref.plugin_name}】中文关键词 '{keyword}' 无可用英文标题，跳过补充搜索")
                return results
            logger.info(f"【{plugin_ref.plugin_name}】检测到中文关键词，对本插件索引器补充异步搜索英文标题：{en_keyword}")
            extra = await plugin_ref._extra_search_async(chain_self, en_keyword, mediainfo, sites, page)
            if extra:
                results.extend(extra)
            return results

        setattr(patched_sync, marker, True)
        setattr(patched_async, marker, True)
        SearchChain._SearchChain__search_all_sites = patched_sync
        SearchChain._SearchChain__async_search_all_sites = patched_async
        logger.info(f"【{self.plugin_name}】搜索链补丁注入成功")

    def _remove_search_patch(self):
        """
        恢复被补丁替换的 SearchChain 方法。
        仅在当前最顶层补丁是本插件时才执行恢复，保证多插件链式补丁的正确性。
        """
        try:
            from app.chain.search import SearchChain
            marker = f"_en_fallback_{self.plugin_config_prefix}"
            if (self._original_search_all is not None and
                    getattr(SearchChain._SearchChain__search_all_sites, marker, False)):
                SearchChain._SearchChain__search_all_sites = self._original_search_all
                self._original_search_all = None
                logger.info(f"【{self.plugin_name}】搜索链同步补丁已恢复")
            if (self._original_async_search_all is not None and
                    getattr(SearchChain._SearchChain__async_search_all_sites, marker, False)):
                SearchChain._SearchChain__async_search_all_sites = self._original_async_search_all
                self._original_async_search_all = None
                logger.info(f"【{self.plugin_name}】搜索链异步补丁已恢复")
        except Exception as e:
            logger.error(f"【{self.plugin_name}】恢复搜索链补丁失败：{self._mask_sensitive(e)}")

    @staticmethod
    def _get_en_keyword(mediainfo) -> Optional[str]:
        """
        从 mediainfo 中提取英文/非中文标题作为回退关键词。
        优先使用 en_title，其次使用非中文的 original_title。
        """
        if mediainfo.en_title:
            return mediainfo.en_title
        if mediainfo.original_title and not StringUtils.is_chinese(mediainfo.original_title):
            return mediainfo.original_title
        return None

    def _extra_search_sync(self, chain_self, en_keyword: str, mediainfo, sites, page: int) -> list:
        """
        同步：对本插件自己的索引器用英文标题发起补充搜索。
        遵循与 __search_all_sites 相同的站点启用过滤逻辑。
        """
        from concurrent.futures import ThreadPoolExecutor, as_completed
        from app.db.systemconfig_oper import SystemConfigOper
        from app.schemas.types import SystemConfigKey

        enabled_ids = sites or SystemConfigOper().get(SystemConfigKey.IndexerSites) or []
        with self._indexers_lock:
            indexer_snapshot = list(self._indexers)
        indexers = [
            idx for idx in indexer_snapshot
            if not enabled_ids or idx.get("id") in enabled_ids
        ]
        if not indexers:
            return []

        results = []
        with ThreadPoolExecutor(max_workers=len(indexers)) as executor:
            tasks = [
                executor.submit(self.search_torrents,
                                site=s, keyword=en_keyword,
                                mtype=mediainfo.type if mediainfo else None,
                                page=page)
                for s in indexers
            ]
            for future in as_completed(tasks):
                try:
                    result = future.result()
                    if result:
                        results.extend(result)
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】补充搜索异常：{self._mask_sensitive(e)}")
        logger.info(f"【{self.plugin_name}】英文标题补充搜索完成，关键词：{en_keyword}，获得 {len(results)} 个结果")
        return results

    async def _extra_search_async(self, chain_self, en_keyword: str, mediainfo, sites, page: int) -> list:
        """
        异步：对本插件自己的索引器用英文标题发起补充搜索。
        """
        import asyncio
        from app.db.systemconfig_oper import SystemConfigOper
        from app.schemas.types import SystemConfigKey

        enabled_ids = sites or SystemConfigOper().get(SystemConfigKey.IndexerSites) or []
        with self._indexers_lock:
            indexer_snapshot = list(self._indexers)
        indexers = [
            idx for idx in indexer_snapshot
            if not enabled_ids or idx.get("id") in enabled_ids
        ]
        if not indexers:
            return []

        results = []
        tasks = [
            chain_self.async_search_torrents(
                site=s, keyword=en_keyword,
                mtype=mediainfo.type if mediainfo else None,
                page=page)
            for s in indexers
        ]
        for coro in asyncio.as_completed(tasks):
            try:
                result = await coro
                if result:
                    results.extend(result)
            except Exception as e:
                logger.error(f"【{self.plugin_name}】补充异步搜索异常：{self._mask_sensitive(e)}")
        logger.info(f"【{self.plugin_name}】英文标题补充异步搜索完成，关键词：{en_keyword}，获得 {len(results)} 个结果")
        return results

    def get_state(self) -> bool:
        """
        Get plugin enabled state.

        Returns:
            True if plugin is enabled, False otherwise
        """
        return self._enabled

    def stop_service(self):
        """
        Stop plugin services and cleanup resources.
        """
        try:
            # Stop scheduler
            if self._scheduler:
                try:
                    self._scheduler.remove_all_jobs()
                    if self._scheduler.running:
                        self._scheduler.shutdown(wait=False)
                    self._scheduler = None
                    logger.info(f"【{self.plugin_name}】定时任务已停止")
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】停止定时任务失败：{str(e)}")

            # 恢复搜索链原始方法
            self._remove_search_patch()

            # Note: We intentionally do NOT unregister indexers from site management
            # This allows sites to persist between plugin restarts and MoviePilot reboots
            # If you need to remove sites, disable them manually in the site management UI
            with self._indexers_lock:
                indexer_count = len(self._indexers)
                self._indexers = []
            if indexer_count:
                logger.info(f"【{self.plugin_name}】服务已停止，{indexer_count} 个索引器保留在站点管理中")

        except Exception as e:
            logger.error(f"【{self.plugin_name}】停止服务异常：{self._mask_sensitive(e)}")

    def get_module(self) -> Dict[str, Any]:
        """
        Declare module methods to hijack system search.

        Returns:
            Dictionary mapping method names to plugin methods
        """
        if not self._enabled:
            logger.debug(f"【{self.plugin_name}】get_module 被调用，但插件未启用，返回空字典")
            return {}

        # Register search and refresh methods
        result = {
            "search_torrents": self.search_torrents,
            "async_search_torrents": self.async_search_torrents,
            "refresh_torrents": self.refresh_torrents,
            "async_refresh_torrents": self.async_refresh_torrents,
            "get_search_page_size": lambda site, keyword=None: 100 if site is not None else None,
        }
        logger.debug(f"【{self.plugin_name}】get_module 被调用，注册 search_torrents/async_search_torrents/refresh_torrents 方法")
        return result

    async def async_search_torrents(
        self,
        site: Dict[str, Any],
        keyword: str,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0
    ) -> List[TorrentInfo]:
        """
        Async wrapper for search_torrents.
        This is the actual method called by MoviePilot's async search system.
        """
        logger.debug(f"【{self.plugin_name}】async_search_torrents 被调用")

        # Delegate to synchronous implementation
        return self.search_torrents(site, keyword, mtype, page)

    def refresh_torrents(
        self,
        site: Dict[str, Any],
        keyword: Optional[str] = None,
        cat: Optional[str] = None,
        page: Optional[int] = 0
    ) -> List[TorrentInfo]:
        """
        Browse latest torrents from a Prowlarr indexer (spider mode).

        Called by MoviePilot when SUBSCRIBE_MODE='spider'. Queries Prowlarr with
        an empty keyword to retrieve the latest available torrents.

        Args:
            site: Site/indexer information dictionary
            keyword: Optional keyword filter (unused in browse mode)
            cat: Optional category filter (unused)
            page: Page number for pagination

        Returns:
            List of TorrentInfo objects
        """
        if site is None or not isinstance(site, dict):
            return []

        site_name = site.get("name", "")
        site_prefix = site_name.split("-")[0] if "-" in site_name else site_name
        if site_prefix != self.plugin_name:
            return []

        # Extract indexer ID deterministically from explicit field or domain prefix
        indexer_id = self._extract_indexer_id(site)
        if indexer_id is None:
            logger.warning(f"【{self.plugin_name}】[refresh] 无法从domain提取索引器ID：{site.get('domain', '')}")
            return []

        logger.info(f"【{self.plugin_name}】开始浏览站点最新种子：{site_name}，索引器ID：{indexer_id}")

        try:
            # Build params for latest-items query (empty q=)
            params = [
                ("indexerIds", indexer_id),
                ("type", "search"),
                ("query", ""),
                ("limit", 100),
                ("offset", page * 100 if page else 0),
            ]
            # Add default categories
            for cat_id in [2000, 5000]:
                params.append(("categories", cat_id))

            api_results = self._search_prowlarr_api(params, indexer_id)
            if not isinstance(api_results, list):
                return []

            results = []
            for item in api_results:
                try:
                    torrent_info = self._parse_torrent_info(item, site_name)
                    if torrent_info:
                        results.append(torrent_info)
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】[refresh] 解析种子失败：{self._mask_sensitive(e)}")

            logger.info(f"【{self.plugin_name}】浏览完成：{site_name} 获取 {len(results)} 个种子")
            return results

        except Exception as e:
            logger.error(f"【{self.plugin_name}】[refresh] 异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
            return []

    async def async_refresh_torrents(
        self,
        site: Dict[str, Any],
        keyword: Optional[str] = None,
        cat: Optional[str] = None,
        page: Optional[int] = 0
    ) -> List[TorrentInfo]:
        """
        Async wrapper for refresh_torrents.
        """
        return self.refresh_torrents(site, keyword, cat, page)

    def search_torrents(
        self,
        site: Dict[str, Any],
        keyword: str,
        mtype: Optional[MediaType] = None,
        page: Optional[int] = 0
    ) -> List[TorrentInfo]:
        """
        Search torrents through Prowlarr API.

        This method is called by MoviePilot's module hijacking system.

        Args:
            site: Site/indexer information dictionary
            keyword: Search keyword
            mtype: Media type (MOVIE or TV)
            page: Page number for pagination

        Returns:
            List of TorrentInfo objects
        """
        # Initialize results
        results = []

        # Validate inputs first
        if site is None or not isinstance(site, dict):
            logger.debug(f"【{self.plugin_name}】站点参数无效")
            return results

        if not keyword:
            logger.debug(f"【{self.plugin_name}】关键词为空")
            return results

        # Extract site name
        site_name = site.get("name", "")
        if not site_name:
            logger.warning(f"【{self.plugin_name}】站点名称为空")
            return results

        # Check if this site belongs to our plugin
        site_prefix = site_name.split("-")[0] if "-" in site_name else site_name
        if site_prefix != self.plugin_name:
            return results

        logger.info(f"【{self.plugin_name}】开始检索站点：{site_name}，关键词：{keyword}")

        try:
            # Check if keyword is IMDb ID (IMDb IDs are always valid)
            is_imdb = self._is_imdb_id(keyword)

            # Filter non-English keywords (Jackett/Prowlarr work best with English)
            if not is_imdb and not self._is_english_keyword(keyword):
                logger.debug(f"【{self.plugin_name}】检测到非英文关键词，跳过搜索：{keyword}")
                return results


            # Extract indexer ID deterministically from site metadata or domain prefix
            domain = site.get("domain", "")
            indexer_name = self._extract_indexer_id(site)
            if indexer_name is None:
                if not domain and site.get("indexer_id") is None:
                    logger.warning(f"【{self.plugin_name}】站点缺少 domain 字段：{site_name}")
                else:
                    logger.warning(f"【{self.plugin_name}】从domain提取的索引器ID无效：{domain}")
                return results
            logger.debug(f"【{self.plugin_name}】提取索引器ID：{indexer_name}")

            # Build search parameters
            search_params = self._build_search_params(
                keyword=keyword,
                indexer_name=indexer_name,
                mtype=mtype,
                page=page
            )

            logger.debug(f"【{self.plugin_name}】开始搜索站点：{site_name}，关键词：{keyword}，索引器ID：{indexer_name}")

            # Execute search API call
            api_results = self._search_prowlarr_api(search_params, indexer_name)

            # Validate API results
            if not isinstance(api_results, list):
                logger.error(f"【{self.plugin_name}】API返回了非列表类型的结果：{type(api_results)}")
                return results

            # Parse results to TorrentInfo
            logger.debug(f"【{self.plugin_name}】索引器 [{indexer_name}] 开始解析 {len(api_results)} 条API结果")
            for idx, item in enumerate(api_results):
                try:
                    if item is None:
                        logger.warning(f"【{self.plugin_name}】跳过空项目 #{idx}")
                        continue

                    torrent_info = self._parse_torrent_info(item, site_name)
                    if torrent_info:
                        results.append(torrent_info)
                        logger.debug(f"【{self.plugin_name}】成功解析项目 #{idx}: {torrent_info.title[:50]}")
                    else:
                        logger.debug(f"【{self.plugin_name}】项目 #{idx} 解析结果为 None")
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】解析种子信息失败 #{idx}：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
                    continue

            logger.info(f"【{self.plugin_name}】搜索完成：{site_name} 从 {len(api_results)} 条原始结果中解析出 {len(results)} 个有效结果")

        except Exception as e:
            logger.error(f"【{self.plugin_name}】搜索异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")

        return results

    def _build_search_params(
        self,
        keyword: str,
        indexer_name: int,
        mtype: Optional[MediaType] = None,
        page: int = 0
    ) -> Dict[str, Any]:
        """
        Build Prowlarr API search parameters.

        Args:
            keyword: Search keyword or IMDb ID
            indexer_name: Prowlarr indexer ID
            mtype: Media type for category filtering
            page: Page number

        Returns:
            Dictionary of search parameters
        """
        # Determine categories based on media type
        categories = self._get_categories(mtype)

        # Check if keyword is an IMDb ID (format: tt1234567)
        is_imdb_id = self._is_imdb_id(keyword)

        # Build parameter list (supports multiple category parameters)
        params = [
            ("indexerIds", indexer_name),
            ("type", "search"),
            ("limit", 100),
            ("offset", page * 100 if page else 0),
        ]

        # Use IMDb ID search if detected
        if is_imdb_id:
            # Extract numeric part from IMDb ID (tt1234567 -> 1234567)
            imdb_numeric = keyword[2:] if keyword.startswith("tt") else keyword
            params.append(("imdbId", imdb_numeric))
            logger.debug(f"【{self.plugin_name}】检测到IMDb ID搜索：{keyword}，使用 imdbId={imdb_numeric}")
        else:
            # Regular keyword search
            params.append(("query", keyword))

        # Add category parameters
        for cat in categories:
            params.append(("categories", cat))

        return params

    @staticmethod
    def _get_categories(mtype: Optional[MediaType] = None) -> List[int]:
        """
        Get Torznab category IDs based on media type.

        Args:
            mtype: Media type (MOVIE, TV, or None for all)

        Returns:
            List of category IDs
        """
        if not mtype:
            return [2000, 5000]  # Both movies and TV
        elif mtype == MediaType.MOVIE:
            return [2000]  # Movies
        elif mtype == MediaType.TV:
            return [5000]  # TV shows
        else:
            return [2000, 5000]

    def _search_prowlarr_api(self, params: List[Tuple[str, Any]], indexer_name: int = None) -> List[Dict[str, Any]]:
        """
        Execute Prowlarr API search request.

        Args:
            params: List of (key, value) tuples for query parameters
            indexer_name: Prowlarr indexer ID (for error logging)

        Returns:
            List of torrent dictionaries from API response
        """
        try:
            # Build URL with query string
            query_string = urlencode(params)
            url = f"{self._host}/api/v1/search?{query_string}"

            headers = {
                "X-Api-Key": self._api_key,
                "Content-Type": "application/json",
                "Accept": "application/json"
            }

            logger.debug(f"【{self.plugin_name}】正在搜索 Prowlarr API: {self._mask_sensitive(url)}")
            logger.debug(f"【{self.plugin_name}】搜索参数：{self._mask_sensitive(params)}")

            response = RequestUtils(
                headers=headers,
                proxies=self._proxy
            ).get_res(url, timeout=60)

            # Check if response is None or False
            if response is None:
                logger.error(f"【{self.plugin_name}】搜索API请求失败：response 为 None")
                return []

            if not response:
                logger.error(f"【{self.plugin_name}】搜索API请求失败：response 为 {type(response)}")
                return []

            # Check if response has required attributes
            if not hasattr(response, 'status_code'):
                logger.error(f"【{self.plugin_name}】响应对象格式异常：response type={type(response)}, "
                           f"has status_code={hasattr(response, 'status_code')}")
                return []

            # Check HTTP status code
            if response.status_code != 200:
                indexer_info = f"索引器 [{indexer_name}] " if indexer_name else ""
                logger.error(f"【{self.plugin_name}】{indexer_info}搜索API请求失败：HTTP {response.status_code}")
                # Try to parse error message from response
                try:
                    error_data = response.json() if hasattr(response, 'json') else None
                    if error_data and isinstance(error_data, dict):
                        error_message = self._parse_prowlarr_error(error_data)
                        if error_message:
                            logger.warning(f"【{self.plugin_name}】{indexer_info}搜索失败：{self._mask_sensitive(error_message)}")
                except Exception:
                    pass
                return []

            # Parse JSON response
            try:
                if not hasattr(response, 'json'):
                    logger.error(f"【{self.plugin_name}】响应对象没有json方法")
                    return []

                data = response.json()
                if data is None:
                    logger.warning(f"【{self.plugin_name}】JSON解析结果为 None")
                    return []

                logger.debug(f"【{self.plugin_name}】成功解析JSON，类型：{type(data)}")
            except Exception as e:
                logger.error(f"【{self.plugin_name}】解析搜索结果JSON失败：{self._mask_sensitive(e)}")
                try:
                    response_text = response.text if hasattr(response, 'text') else ''
                    logger.debug(f"【{self.plugin_name}】原始响应：{self._mask_sensitive(response_text[:500])}")
                except Exception:
                    pass
                return []

            # Check if response is an error object (dict with message field)
            if isinstance(data, dict):
                indexer_info = f"索引器 [{indexer_name}] " if indexer_name else ""
                error_message = self._parse_prowlarr_error(data)
                if error_message:
                    logger.warning(f"【{self.plugin_name}】{indexer_info}搜索失败：{self._mask_sensitive(error_message)}")
                    return []
                # If not an error but still a dict, it's unexpected
                logger.error(f"【{self.plugin_name}】{indexer_info}API返回格式错误：期望列表，得到字典")
                return []

            if not isinstance(data, list):
                logger.error(f"【{self.plugin_name}】API返回格式错误：期望列表，得到 {type(data)}")
                return []

            indexer_info = f"索引器 [{indexer_name}] " if indexer_name else ""
            logger.debug(f"【{self.plugin_name}】{indexer_info}成功获取 {len(data)} 条搜索结果")
            return data

        except Exception as e:
            logger.error(f"【{self.plugin_name}】搜索API异常：{self._mask_sensitive(e)}\n{self._mask_sensitive(traceback.format_exc())}")
            return []

    def _parse_torrent_info(self, item: Dict[str, Any], site_name: str) -> Optional[TorrentInfo]:
        """
        Parse Prowlarr API response item to TorrentInfo object.

        Args:
            item: Single torrent item from API response
            site_name: Site name for attribution

        Returns:
            TorrentInfo object or None if parsing fails
        """
        try:
            # Validate item is not None
            if item is None:
                logger.warning(f"【{self.plugin_name}】item 为 None，跳过")
                return None

            # Validate item is a dictionary
            if not isinstance(item, dict):
                logger.error(f"【{self.plugin_name}】种子信息格式错误：期望字典，得到 {type(item)}")
                return None

            # Extract required fields with safe get
            title = item.get("title", "") if item else ""
            if not title:
                logger.debug(f"【{self.plugin_name}】跳过无标题的结果")
                return None

            # Get download URL (prefer direct download over magnet)
            download_url = item.get("downloadUrl", "") if item else ""
            magnet_url = item.get("magnetUrl", "") if item else ""
            enclosure = download_url or magnet_url
            if not enclosure:
                logger.debug(f"【{self.plugin_name}】跳过无下载链接的结果：{title}")
                return None

            # Parse indexer flags (Prowlarr returns a string array)
            # Prowlarr indexerFlags 常见字符串值：
            # "g_freeleech" / "freeleech" = 免费下载
            # "g_halfleech" / "halfleech" = 半价下载
            # "g_doubleupload" / "doubleupload" = 双倍上传
            # "g_internal" / "internal" = 内部发布
            indexer_flags = item.get("indexerFlags", [])
            download_volume_factor = 1.0
            upload_volume_factor = 1.0

            if isinstance(indexer_flags, list) and indexer_flags:
                # Convert all flags to lowercase for case-insensitive comparison
                flags_lower = [str(flag).lower() for flag in indexer_flags]

                # Check for freeleech variants
                freeleech_flags = ["g_freeleech", "freeleech", "g_personalfreeleech", "personalfreeleech"]
                halfleech_flags = ["g_halfleech", "halfleech"]
                doubleupload_flags = ["g_doubleupload", "doubleupload"]

                # Freeleech (完全免费)
                if any(flag in flags_lower for flag in freeleech_flags):
                    download_volume_factor = 0.0
                # Halfleech (半价)
                elif any(flag in flags_lower for flag in halfleech_flags):
                    download_volume_factor = 0.5

                # DoubleUpload (双倍上传)
                if any(flag in flags_lower for flag in doubleupload_flags):
                    upload_volume_factor = 2.0

                # 记录所有标志用于调试
                if flags_lower:
                    logger.debug(f"【{self.plugin_name}】种子标志：{title[:50]}... -> flags={flags_lower}")
            elif isinstance(indexer_flags, int):
                # 兼容旧版数字格式（位运算）
                if indexer_flags & 1 or indexer_flags & 32:  # Freeleech
                    download_volume_factor = 0.0
                elif indexer_flags & 4:  # Halfleech
                    download_volume_factor = 0.5

                if indexer_flags & 8:  # DoubleUpload
                    upload_volume_factor = 2.0

            # 记录促销信息（仅在有促销时）
            if download_volume_factor < 1.0 or upload_volume_factor > 1.0:
                promo_info = []
                if download_volume_factor == 0.0:
                    promo_info.append("免费")
                elif download_volume_factor == 0.5:
                    promo_info.append("半价")
                if upload_volume_factor == 2.0:
                    promo_info.append("2X上传")
                logger.debug(f"【{self.plugin_name}】种子促销：{title[:50]}... -> {', '.join(promo_info)}")

            # Build TorrentInfo object
            torrent = TorrentInfo(
                title=title,
                enclosure=enclosure,
                description=item.get("sortTitle", ""),
                size=item.get("size", 0),
                seeders=item.get("seeders", 0),
                peers=item.get("leechers", 0),
                page_url=item.get("infoUrl") or item.get("guid", ""),
                site_name=site_name,
                pubdate=self._parse_publish_date(item.get("publishDate", "")),
                imdbid=self._format_imdb_id(item.get("imdbId")),
                downloadvolumefactor=download_volume_factor,
                uploadvolumefactor=upload_volume_factor,
                category=self._torrent_category(item.get("categories")),
            )

            return torrent

        except Exception as e:
            logger.error(f"【{self.plugin_name}】解析种子信息异常：{self._mask_sensitive(e)}")
            return None

    @staticmethod
    def _torrent_category(categories: Any) -> Optional[str]:
        """Map Prowlarr's actual Torznab category IDs to MoviePilot media type."""
        for category in categories or []:
            try:
                category_id = int(category.get("id") if isinstance(category, dict) else category)
            except (TypeError, ValueError):
                continue
            top_level = category_id // 1000 * 1000
            if top_level == 2000:
                return "movie"
            if top_level == 5000:
                return "tv"
        return None

    @staticmethod
    def _parse_publish_date(date_str: str) -> str:
        """
        Parse ISO 8601 date string to MoviePilot format.

        Args:
            date_str: ISO 8601 date string (e.g., "2023-06-15T12:34:56Z")

        Returns:
            Formatted date string (YYYY-MM-DD HH:MM:SS)
        """
        try:
            if not date_str:
                return ""

            # Parse ISO 8601 format
            dt = datetime.fromisoformat(date_str.replace("Z", "+00:00"))

            # Format to MoviePilot standard
            return dt.strftime("%Y-%m-%d %H:%M:%S")

        except Exception:
            return date_str  # Return original if parsing fails

    def _parse_prowlarr_error(self, error_data: Dict[str, Any]) -> Optional[str]:
        """
        Parse Prowlarr error JSON response and extract error message.

        Args:
            error_data: Error response dictionary

        Returns:
            Error message string if this is an error response, None otherwise
        """
        try:
            # Check if this is an error response (has 'message' field)
            if not isinstance(error_data, dict):
                return None

            message = error_data.get("message", "")

            # If no message field, this is not an error response
            if not message:
                return None

            # Return the message directly without translation (sanitized)
            return self._mask_sensitive(message.strip())

        except Exception as e:
            logger.debug(f"【{self.plugin_name}】解析错误响应失败：{self._mask_sensitive(e)}")
            return None

    @staticmethod
    def _is_imdb_id(keyword: str) -> bool:
        """
        Check if keyword is an IMDb ID (format: tt followed by digits).

        Args:
            keyword: Search keyword to check

        Returns:
            True if keyword is an IMDb ID, False otherwise
        """
        if not keyword:
            return False

        # IMDb ID format: tt followed by at least 7 digits (e.g., tt0133093, tt8289930)
        return bool(re.match(r'^tt\d{7,}$', keyword.strip()))

    @staticmethod
    def _is_english_keyword(keyword: str) -> bool:
        """
        Check if keyword is primarily English (allow English letters, numbers, common symbols).

        Args:
            keyword: Search keyword to check

        Returns:
            True if keyword is English or contains significant English content, False otherwise
        """
        if not keyword:
            return False

        # Remove common punctuation and spaces
        cleaned = re.sub(r'[.,!?;:()\[\]{}\s\-_]+', '', keyword)

        if not cleaned:
            return True  # Only punctuation, allow it

        # Count different character types
        ascii_count = sum(1 for c in cleaned if ord(c) < 128)
        total_count = len(cleaned)

        # If more than 50% are ASCII characters, consider it English
        if total_count == 0:
            return True

        ascii_ratio = ascii_count / total_count

        # Check for CJK (Chinese, Japanese, Korean) characters
        cjk_count = sum(1 for c in cleaned if '\u4e00' <= c <= '\u9fff' or  # Chinese
                       '\u3040' <= c <= '\u309f' or  # Hiragana
                       '\u30a0' <= c <= '\u30ff' or  # Katakana
                       '\uac00' <= c <= '\ud7af')    # Korean

        # If contains significant CJK characters, reject
        if cjk_count > 0 and cjk_count / total_count > 0.3:
            return False

        # Allow if majority is ASCII
        return ascii_ratio > 0.5

    @staticmethod
    def _format_imdb_id(imdb_id: Any) -> str:
        """
        Format IMDB ID to standard tt prefix format.

        Args:
            imdb_id: IMDB ID (integer or string)

        Returns:
            Formatted IMDB ID string (e.g., "tt0137523")
        """
        try:
            if not imdb_id:
                return ""

            # Convert to string
            imdb_str = str(imdb_id)

            # Add tt prefix if missing
            if not imdb_str.startswith("tt"):
                imdb_str = f"tt{imdb_str}"

            return imdb_str

        except Exception:
            return ""

    def get_form(self) -> Tuple[List[dict], Dict[str, Any]]:
        """
        Get plugin configuration form for web UI.

        Returns:
            Tuple of (form_elements, default_config)
        """
        return [
            {
                'component': 'VForm',
                'content': [
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VSwitch',
                                        'props': {
                                            'model': 'enabled',
                                            'label': '启用插件',
                                            'hint': '开启后将使用Prowlarr进行搜索',
                                            'persistent-hint': True
                                        }
                                    }
                                ]
                            },
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VSwitch',
                                        'props': {
                                            'model': 'onlyonce',
                                            'label': '立即运行一次',
                                            'hint': '插件将立即同步索引器列表',
                                            'persistent-hint': True
                                        }
                                    }
                                ]
                            }
                        ]
                    },
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VTextField',
                                        'props': {
                                            'model': 'host',
                                            'label': '服务器地址',
                                            'placeholder': 'http://127.0.0.1:9696',
                                            'hint': 'Prowlarr服务器地址，如：http://127.0.0.1:9696',
                                            'persistent-hint': True
                                        }
                                    }
                                ]
                            },
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VTextField',
                                        'props': {
                                            'model': 'api_key',
                                            'label': 'API密钥',
                                            'placeholder': '',
                                            'hint': '在Prowlarr设置→通用→安全→API密钥中获取',
                                            'persistent-hint': True,
                                            'type': 'password'
                                        }
                                    }
                                ]
                            }
                        ]
                    },
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VTextField',
                                        'props': {
                                            'model': 'cron',
                                            'label': '同步周期',
                                            'placeholder': '0 0 */12 * *',
                                            'hint': 'Cron表达式，默认每12小时同步一次索引器',
                                            'persistent-hint': True
                                        }
                                    }
                                ]
                            },
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 6},
                                'content': [
                                    {
                                        'component': 'VSwitch',
                                        'props': {
                                            'model': 'proxy',
                                            'label': '使用代理',
                                            'hint': '访问Prowlarr时使用系统代理',
                                            'persistent-hint': True
                                        }
                                    }
                                ]
                            }
                        ]
                    },
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12},
                                'content': [
                                    {
                                        'component': 'VAlert',
                                        'props': {
                                            'type': 'info',
                                            'variant': 'tonal',
                                            'border': 'start',
                                            'title': '配置步骤',
                                            'text': '① 填写Prowlarr服务器地址和API密钥 → ② 保存并启用「立即运行一次」同步索引器 → ③ 在「站点管理」中添加站点（使用插件详情页的domain作为站点地址）→ ④ （可选）上一步新增的站点中填入RSS地址'
                                        }
                                    }
                                ]
                            }
                        ]
                    },
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12},
                                'content': [
                                    {
                                        'component': 'VAlert',
                                        'props': {
                                            'type': 'warning',
                                            'variant': 'tonal',
                                            'border': 'start',
                                            'title': '获取API密钥',
                                            'text': '在Prowlarr中打开「设置 → 通用 → 安全 → API密钥」即可查看和复制。'
                                        }
                                    }
                                ]
                            }
                        ]
                    },
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12},
                                'content': [
                                    {
                                        'component': 'VAlert',
                                        'props': {
                                            'type': 'success',
                                            'variant': 'tonal',
                                            'border': 'start',
                                            'text': '📖 使用说明：https://github.com/mitlearn/MoviePilot-PluginsV2/blob/main/plugins.v2/prowlarrindexer/README.md#-快速开始\n❓ 常见问题：https://github.com/mitlearn/MoviePilot-PluginsV2/blob/main/plugins.v2/prowlarrindexer/README.md#-常见问题'
                                        }
                                    }
                                ]
                            }
                        ]
                    }
                ]
            }
        ], {
            "enabled": False,
            "host": "",
            "api_key": "",
            "proxy": False,
            "cron": "0 0 */12 * *",
            "onlyonce": False
        }

    def get_page(self) -> List[dict]:
        """
        拼装插件详情页面，需要返回页面配置，同时附带数据
        """
        with self._indexers_lock:
            indexers = list(self._indexers)

        # Build status info
        status_info = []
        if self._enabled:
            status_info.append('状态：运行中')
        else:
            status_info.append('状态：已停用')

        if self._last_update:
            status_info.append(f'最后同步：{self._last_update.strftime("%Y-%m-%d %H:%M:%S")}')

        status_info.append(f'索引器数量：{len(indexers)}')

        # Build custom table rows without exposing raw apikey in DOM
        # Column layout: 索引器名称(4) | 隐私类型(2) | 站点domain(3) | RSS端点(3)
        header_row = {
            'component': 'VRow',
            'props': {'class': 'font-weight-bold text-caption align-center py-1 px-2'},
            'content': [
                {'component': 'VCol', 'props': {'cols': 4}, 'content': [{'component': 'span', 'text': '索引器名称'}]},
                {'component': 'VCol', 'props': {'cols': 2}, 'content': [{'component': 'span', 'text': '隐私类型'}]},
                {'component': 'VCol', 'props': {'cols': 3}, 'content': [{'component': 'span', 'text': '站点domain'}]},
                {'component': 'VCol', 'props': {'cols': 3}, 'content': [{'component': 'span', 'text': 'RSS端点（已脱敏）'}]},
            ]
        }

        data_rows = []
        for site in indexers:
            privacy = site.get("privacy", "private")
            if privacy == "public":
                privacy_text = "公开"
            elif privacy == "semiPrivate":
                privacy_text = "半私有"
            else:
                privacy_text = "私有"

            display_name = site.get("name", "Unknown")
            domain = site.get("domain", "N/A")
            rss_url = site.get("rss", "")
            masked_rss = sanitize_url(rss_url) if rss_url else ""

            rss_col_content = (
                [{'component': 'span',
                  'props': {'title': masked_rss, 'class': 'text-truncate d-inline-block', 'style': 'max-width: 100%'},
                  'text': masked_rss}]
                if masked_rss else
                [{'component': 'span', 'text': '-'}]
            )

            data_rows.append({
                'component': 'VRow',
                'props': {'class': 'text-caption align-center py-1 px-2'},
                'content': [
                    {'component': 'VCol', 'props': {'cols': 4, 'class': 'text-truncate'}, 'content': [{'component': 'span', 'text': display_name}]},
                    {'component': 'VCol', 'props': {'cols': 2}, 'content': [{'component': 'span', 'text': privacy_text}]},
                    {'component': 'VCol', 'props': {'cols': 3, 'class': 'text-truncate'}, 'content': [{'component': 'span', 'text': domain}]},
                    {'component': 'VCol', 'props': {'cols': 3, 'class': 'text-truncate'}, 'content': rss_col_content},
                ]
            })

        # Build page elements
        page = [
            # ── 状态行 ──────────────────────────────────
            {
                'component': 'VRow',
                'content': [
                    {
                        'component': 'VCol',
                        'props': {'cols': 12},
                        'content': [
                            {
                                'component': 'VAlert',
                                'props': {
                                    'type': 'success' if self._enabled else 'info',
                                    'variant': 'tonal',
                                    'text': ' | '.join(status_info)
                                }
                            }
                        ]
                    }
                ]
            },
            # ── 索引器列表（脱敏显示 RSS 端点）────────────────
            {
                'component': 'VRow',
                'content': [
                    {
                        'component': 'VCol',
                        'props': {'cols': 12},
                        'content': [
                            {
                                'component': 'VCard',
                                'props': {'class': 'pa-0'},
                                'content': [
                                    {
                                        'component': 'VCardText',
                                        'props': {'class': 'pa-2'},
                                        'content': [
                                            {
                                                'component': 'div',
                                                'props': {'style': 'max-height:30rem; overflow-y:auto'},
                                                'content': [header_row] + data_rows
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    }
                ]
            },
            # ── RSS 安全获取提示 ────────────────────────────
            {
                'component': 'VRow',
                'content': [
                    {
                        'component': 'VCol',
                        'props': {'cols': 12},
                        'content': [
                            {
                                'component': 'VAlert',
                                'props': {
                                    'type': 'info',
                                    'variant': 'tonal',
                                    'text': '出于安全考虑，详情页已对 RSS URL 中的 apikey 进行脱敏且不渲染带密钥的超链接。如需手动复制完整 RSS 地址，请在登录状态下调用 GET /api/v1/plugin/ProwlarrIndexer/rss_url?indexer_id=<ID>（Bearer 鉴权）或在 Prowlarr 后台获取；系统站点管理内已自动写入可用 RSS 地址。'
                                }
                            }
                        ]
                    }
                ]
            },
        ]

        return page

    def get_indexers(self) -> List[Dict[str, Any]]:
        """
        返回插件管理的索引器列表，供系统查询（脱敏处理 RSS 中的 API 密钥）

        Returns:
            List of indexer dictionaries
        """
        with self._indexers_lock:
            return [
                {**idx, "rss": sanitize_url(idx["rss"])} if idx.get("rss") else dict(idx)
                for idx in self._indexers
            ]

    def get_rss_url(self, indexer_id: Optional[int] = None) -> Dict[str, Any]:
        """
        Return the complete RSS URL for a specific Prowlarr indexer (Bearer-authenticated).

        Args:
            indexer_id: Prowlarr numeric indexer ID

        Returns:
            Dictionary containing RSS URL data or error message
        """
        if not self._enabled:
            return {"success": False, "message": "插件未启用", "data": None}
        if indexer_id is None:
            return {"success": False, "message": "请提供 indexer_id 参数", "data": None}

        with self._indexers_lock:
            indexers = list(self._indexers)
        for indexer in indexers:
            if self._extract_indexer_id(indexer) == indexer_id:
                return {
                    "success": True,
                    "message": "获取成功",
                    "data": {
                        "indexer_id": indexer_id,
                        "name": indexer.get("name", ""),
                        "domain": indexer.get("domain", ""),
                        "rss": indexer.get("rss", ""),
                    },
                }
        return {"success": False, "message": f"未找到索引器：{indexer_id}", "data": None}

    def api_search(self, keyword: str, indexer_id: int = None, mtype: str = None, page: int = 0) -> List[Dict[str, Any]]:
        """
        API搜索端点：搜索种子资源

        Args:
            keyword: 搜索关键词（必填）
            indexer_id: Prowlarr索引器ID（可选，不填则搜索所有索引器）
            mtype: 媒体类型，movie或tv（可选）
            page: 页码，默认0

        Returns:
            种子信息列表，每个种子包含：title, size, seeders, peers, page_url, enclosure等字段
        """
        if not self._enabled:
            return []

        if not keyword:
            return []

        # 转换媒体类型字符串为MediaType枚举
        media_type = None
        if mtype:
            if mtype.lower() == "movie":
                media_type = MediaType.MOVIE
            elif mtype.lower() == "tv":
                media_type = MediaType.TV

        results = []

        with self._indexers_lock:
            indexer_snapshot = list(self._indexers)

        # 如果指定了索引器ID，只搜索该索引器
        if indexer_id is not None:
            target_indexer = None
            for indexer in indexer_snapshot:
                if self._extract_indexer_id(indexer) == indexer_id:
                    target_indexer = indexer
                    break

            if target_indexer:
                torrents = self.search_torrents(target_indexer, keyword, media_type, page)
                results.extend(torrents)
        else:
            # 搜索所有索引器
            for indexer in indexer_snapshot:
                try:
                    torrents = self.search_torrents(indexer, keyword, media_type, page)
                    results.extend(torrents)
                except Exception as e:
                    logger.error(f"【{self.plugin_name}】搜索索引器 {indexer.get('name')} 失败：{self._mask_sensitive(e)}")
                    continue

        # 转换TorrentInfo对象为字典
        return [
            {
                "title": t.title,
                "description": t.description,
                "enclosure": t.enclosure,
                "page_url": t.page_url,
                "size": t.size,
                "seeders": t.seeders,
                "peers": t.peers,
                "pubdate": t.pubdate,
                "imdbid": t.imdbid,
                "downloadvolumefactor": t.downloadvolumefactor,
                "uploadvolumefactor": t.uploadvolumefactor,
                "site_name": t.site_name,
                "grabs": t.grabs,
            }
            for t in results
        ]

    def get_api(self) -> List[Dict[str, Any]]:
        """
        Get plugin API endpoints.

        Returns:
            List of API endpoint definitions
        """
        # 提供 API 端点返回索引器列表、RSS链接获取和搜索功能
        return [
            {
                "path": "/indexers",
                "endpoint": self.get_indexers,
                "methods": ["GET"],
                "summary": "获取索引器列表",
                "description": "返回所有已注册的 Prowlarr 索引器（RSS 密钥已脱敏）"
            },
            {
                "path": "/rss_url",
                "endpoint": self.get_rss_url,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "获取索引器RSS链接",
                "description": "按 indexer_id 获取指定索引器的完整 RSS 订阅地址（需 Bearer 登录态鉴权）"
            },
            {
                "path": "/search",
                "endpoint": self.api_search,
                "methods": ["GET"],
                "summary": "搜索种子资源",
                "description": "通过Prowlarr搜索种子资源。参数：keyword(必填), indexer_id(可选), mtype(可选: movie/tv), page(可选，默认0)"
            }
        ]

    def get_command(self) -> List[Dict[str, Any]]:
        """
        注册插件远程命令

        Returns:
            命令列表
        """
        return [
            {
                "cmd": "/prowlarr_search",
                "event": EventType.PluginAction,
                "desc": "Prowlarr搜索",
                "category": "索引器",
                "data": {
                    "action": "prowlarr_search"
                }
            },
            {
                "cmd": "/prowlarr_sites",
                "event": EventType.PluginAction,
                "desc": "Prowlarr站点列表",
                "category": "索引器",
                "data": {
                    "action": "prowlarr_sites"
                }
            }
        ]

    @eventmanager.register(EventType.PluginAction)
    def command_action(self, event: Event):
        """
        远程命令响应

        支持的命令：
        1. /prowlarr_search 关键词 [分类] [索引器ID]
        2. /prowlarr_sites - 列出所有索引站点

        示例：
        /prowlarr_search The Matrix
        /prowlarr_search The Matrix movie
        /prowlarr_search The Matrix movie 12
        /prowlarr_search tt0133093
        /prowlarr_sites
        """
        if not self._enabled:
            return

        event_data = event.event_data
        if not event_data:
            return

        action = event_data.get("action")
        if not action:
            return

        # 获取用户信息
        channel = event_data.get("channel")
        source = event_data.get("source")
        user = event_data.get("user")

        # 处理站点列表命令
        if action == "prowlarr_sites":
            self._handle_sites_command(channel, source, user)
            return

        # 处理搜索命令
        if action != "prowlarr_search":
            return

        # 获取命令文本
        args = event_data.get("args", "")
        if not args:
            self.post_message(
                channel=channel,
                title="❌ Prowlarr搜索失败",
                text="请提供搜索关键词\n\n"
                     "用法：/prowlarr_search 关键词 [分类] [索引器ID]\n"
                     "分类：movie 或 tv\n"
                     "示例：/prowlarr_search The Matrix movie 12",
                userid=user
            )
            return

        # 解析参数
        parts = args.strip().split()
        if len(parts) < 1:
            self.post_message(
                channel=channel,
                title="❌ Prowlarr搜索失败",
                text="请提供搜索关键词",
                userid=user
            )
            return

        keyword = parts[0]
        mtype = None
        indexer_id = None

        # 解析可选参数
        if len(parts) > 1:
            if parts[1].lower() in ["movie", "tv"]:
                mtype = parts[1].lower()
                if len(parts) > 2 and parts[2].isdigit():
                    indexer_id = int(parts[2])
            elif parts[1].isdigit():
                indexer_id = int(parts[1])

        # 转换媒体类型
        media_type = None
        if mtype:
            media_type = MediaType.MOVIE if mtype == "movie" else MediaType.TV

        # 发送搜索开始提示
        search_info = f"关键词：{keyword}"
        if mtype:
            search_info += f"\n分类：{mtype}"
        if indexer_id:
            search_info += f"\n索引器ID：{indexer_id}"

        self.post_message(
            channel=channel,
            title="🔍 Prowlarr搜索中...",
            text=search_info,
            userid=user
        )

        try:
            # 执行搜索
            results = self.api_search(keyword=keyword, indexer_id=indexer_id, mtype=mtype, page=0)

            if not results:
                self.post_message(
                    channel=channel,
                    title="📭 未找到结果",
                    text=f"关键词：{keyword}\n未搜索到任何种子",
                    userid=user
                )
                return

            # 格式化结果（限制显示前10条）
            max_display = 10
            result_text = f"找到 {len(results)} 条结果，显示前 {min(len(results), max_display)} 条：\n\n"

            for idx, torrent in enumerate(results[:max_display], 1):
                # 格式化大小
                size_gb = torrent['size'] / (1024**3) if torrent['size'] > 0 else 0

                # 促销标志
                promo = []
                if torrent['downloadvolumefactor'] == 0.0:
                    promo.append("🆓")
                elif torrent['downloadvolumefactor'] == 0.5:
                    promo.append("50%")
                if torrent['uploadvolumefactor'] == 2.0:
                    promo.append("2xUp")
                promo_str = " ".join(promo) if promo else ""

                result_text += (
                    f"{idx}. {torrent['title']}\n"
                    f"   大小: {size_gb:.2f}GB | "
                    f"做种: {torrent['seeders']} | "
                    f"下载: {torrent['peers']}\n"
                    f"   站点: {torrent['site_name']}"
                )

                # 显示完成数
                if torrent.get('grabs'):
                    result_text += f" | 完成: {torrent['grabs']}"

                result_text += "\n"

                if promo_str:
                    result_text += f"   促销: {promo_str}\n"

                result_text += "\n"

            self.post_message(
                channel=channel,
                title="✅ Prowlarr搜索完成",
                text=result_text.strip(),
                userid=user
            )

        except Exception as e:
            safe_err = self._mask_sensitive(e)
            logger.error(f"【{self.plugin_name}】远程搜索失败：{safe_err}\n{self._mask_sensitive(traceback.format_exc())}")
            self.post_message(
                channel=channel,
                title="❌ Prowlarr搜索失败",
                text=f"搜索过程中发生错误：{safe_err}",
                userid=user
            )

    def _handle_sites_command(self, channel, source, user):
        """
        处理站点列表命令

        Args:
            channel: 消息渠道
            source: 消息来源
            user: 用户ID
        """
        try:
            with self._indexers_lock:
                indexers = list(self._indexers)

            if not indexers:
                self.post_message(
                    channel=channel,
                    title="📋 Prowlarr站点列表",
                    text="当前没有已注册的索引器\n请先配置并启用插件",
                    userid=user
                )
                return

            # 统计信息
            total = len(indexers)
            private_count = sum(1 for idx in indexers if idx.get("privacy") == "private")
            semi_private_count = sum(1 for idx in indexers if idx.get("privacy") == "semiPrivate")

            # 构建站点列表
            sites_text = f"共 {total} 个索引器（私有:{private_count} | 半私有:{semi_private_count}）\n\n"

            for idx, indexer in enumerate(indexers, 1):
                # 隐私类型标识
                privacy = indexer.get("privacy", "private")
                if privacy == "private":
                    privacy_icon = "🔒"
                elif privacy == "semiPrivate":
                    privacy_icon = "🔓"
                else:
                    privacy_icon = "🌐"

                # 站点名称（去掉插件前缀）
                site_name = indexer.get("name", "Unknown")
                if site_name.startswith(f"{self.plugin_name}-"):
                    site_name = site_name[len(f"{self.plugin_name}-"):]

                sites_text += f"{idx}. {privacy_icon} {site_name}\n"

            self.post_message(
                channel=channel,
                title="📋 Prowlarr站点列表",
                text=sites_text.strip(),
                userid=user
            )

        except Exception as e:
            safe_err = self._mask_sensitive(e)
            logger.error(f"【{self.plugin_name}】获取站点列表失败：{safe_err}\n{self._mask_sensitive(traceback.format_exc())}")
            self.post_message(
                channel=channel,
                title="❌ 获取站点列表失败",
                text=f"发生错误：{safe_err}",
                userid=user
            )

    def get_agent_tools(self) -> List[Type]:
        """
        获取插件智能体工具
        返回工具类列表，每个工具类必须继承自 MoviePilotTool
        """
        return [SearchTorrentsTool, ListIndexersTool]
