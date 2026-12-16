# -*- coding: utf-8 -*-
"""
Async and sync HTTP client for Prowlarr API v1.
"""

import asyncio
import time
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import urlencode, urlparse

from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.network import AsyncRequestUtils, RequestUtils

from .parser import is_imdb_id, parse_prowlarr_error, sanitize_url


class ProwlarrClient:
    """Async-first Prowlarr HTTP client with strict credential masking."""

    def __init__(
        self,
        host: str,
        api_key: str,
        proxy: bool = False,
        plugin_name: str = "Prowlarr索引器",
    ) -> None:
        self.host = (host or "").strip().rstrip("/")
        self.api_key = (api_key or "").strip()
        self.proxy = bool(proxy)
        self.plugin_name = plugin_name

    def _headers(self) -> Dict[str, str]:
        return {
            "X-Api-Key": self.api_key,
            "Content-Type": "application/json",
            "Accept": "application/json",
        }

    def _proxies(self) -> Optional[Dict[str, Any]]:
        return getattr(settings, "PROXY", None) if self.proxy else None

    @staticmethod
    def validate_host(host: str) -> Optional[str]:
        """Validate host URL format; returns error string or None if valid."""
        if not host:
            return "缺少服务器地址"
        parsed = urlparse(host)
        if parsed.scheme not in ("http", "https") or not parsed.netloc:
            return "服务器地址必须以 http:// 或 https:// 开头"
        return None

    async def _async_get(self, url: str, timeout: int = 30) -> Any:
        client = AsyncRequestUtils(
            headers=self._headers(),
            proxies=self._proxies(),
            timeout=timeout,
        )
        return await client.get_res(url)

    def _sync_get(self, url: str, timeout: int = 30) -> Any:
        client = RequestUtils(
            headers=self._headers(),
            proxies=self._proxies(),
            timeout=timeout,
        )
        return client.get_res(url)

    async def async_test_connection(
        self,
    ) -> Tuple[bool, str, Optional[int], int, Optional[str]]:
        """
        Test Prowlarr connectivity and API authentication.

        Returns:
            (success, message, latency_ms, enabled_indexer_count, version)
        """
        host_err = self.validate_host(self.host)
        if host_err:
            return False, host_err, None, 0, None
        if not self.api_key:
            return False, "缺少 API 密钥", None, 0, None

        started = time.perf_counter()
        version: Optional[str] = None
        try:
            status_url = f"{self.host}/api/v1/system/status"
            status_res = await self._async_get(status_url, timeout=15)
            latency_ms = int((time.perf_counter() - started) * 1000)

            if status_res is None:
                return False, "连接失败：服务器无响应，请检查地址与网络", latency_ms, 0, None

            status_code = getattr(status_res, "status_code", 0)
            if status_code in (401, 403):
                return False, f"认证失败：API 密钥无效 (HTTP {status_code})", latency_ms, 0, None
            if status_code != 200:
                return False, f"连接失败：HTTP {status_code}", latency_ms, 0, None

            try:
                status_data = status_res.json()
                if isinstance(status_data, dict):
                    version = str(status_data.get("version") or "") or None
            except Exception:
                pass

            indexers = await self.async_get_indexers()
            ver_part = f" v{version}" if version else ""
            msg = f"连接成功 (Prowlarr{ver_part}，已启用 {len(indexers)} 个索引器)"
            return True, msg, latency_ms, len(indexers), version
        except Exception as exc:
            latency_ms = int((time.perf_counter() - started) * 1000)
            return (
                False,
                f"连接异常：{sanitize_url(exc, self.api_key)}",
                latency_ms,
                0,
                None,
            )

    async def async_get_indexers(self) -> List[Dict[str, Any]]:
        """Fetch enabled indexers from Prowlarr /api/v1/indexer."""
        url = f"{self.host}/api/v1/indexer"
        try:
            logger.debug(f"【{self.plugin_name}】正在获取索引器列表：{sanitize_url(url, self.api_key)}")
            response = await self._async_get(url, timeout=30)
            if response is None:
                logger.error(f"【{self.plugin_name}】API请求失败：无响应")
                return []
            if response.status_code != 200:
                logger.error(
                    f"【{self.plugin_name}】API请求失败：HTTP {response.status_code}"
                )
                return []
            indexers = response.json()
            if not isinstance(indexers, list):
                logger.error(
                    f"【{self.plugin_name}】API返回格式错误：期望列表，得到 {type(indexers).__name__}"
                )
                return []
            enabled = [
                idx for idx in indexers if isinstance(idx, dict) and idx.get("enable", False)
            ]
            logger.info(
                f"【{self.plugin_name}】获取到 {len(enabled)} 个已启用的索引器（总计 {len(indexers)} 个）"
            )
            return enabled
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】获取索引器列表异常：{sanitize_url(exc, self.api_key)}"
            )
            return []

    async def async_get_indexer_detail(self, indexer_id: int) -> Optional[Dict[str, Any]]:
        """Fetch single indexer detail including capabilities from Prowlarr."""
        url = f"{self.host}/api/v1/indexer/{indexer_id}"
        try:
            response = await self._async_get(url, timeout=15)
            if response is None or response.status_code != 200:
                logger.debug(f"【{self.plugin_name}】无法获取索引器 {indexer_id} 的分类信息")
                return None
            detail = response.json()
            return detail if isinstance(detail, dict) else None
        except Exception as exc:
            logger.debug(
                f"【{self.plugin_name}】获取索引器 {indexer_id} 详情异常：{sanitize_url(exc, self.api_key)}"
            )
            return None

    async def async_get_indexers_with_details(
        self, concurrency: int = 6
    ) -> List[Tuple[Dict[str, Any], Optional[Dict[str, Any]]]]:
        """
        Fetch enabled indexers and resolve capabilities concurrently (bounded by Semaphore).
        Reuses inline capabilities when already included in /api/v1/indexer.
        """
        indexers = await self.async_get_indexers()
        if not indexers:
            return []

        sem = asyncio.Semaphore(concurrency)

        async def resolve_one(
            idx_data: Dict[str, Any]
        ) -> Tuple[Dict[str, Any], Optional[Dict[str, Any]]]:
            caps = idx_data.get("capabilities")
            if isinstance(caps, dict) and caps.get("categories"):
                return idx_data, idx_data
            idx_id = idx_data.get("id")
            if idx_id is None or not str(idx_id).strip().isdigit():
                return idx_data, None
            async with sem:
                detail = await self.async_get_indexer_detail(int(idx_id))
            return idx_data, detail

        resolved = await asyncio.gather(
            *(resolve_one(idx) for idx in indexers),
            return_exceptions=True,
        )
        pairs: List[Tuple[Dict[str, Any], Optional[Dict[str, Any]]]] = []
        for idx_data, item in zip(indexers, resolved):
            if isinstance(item, BaseException):
                logger.error(
                    f"【{self.plugin_name}】获取索引器详情失败：{sanitize_url(item, self.api_key)}"
                )
                pairs.append((idx_data, None))
            else:
                pairs.append(item)
        return pairs

    def build_search_params(
        self,
        keyword: str,
        indexer_ids: List[int],
        categories: List[int],
        page: int = 0,
        is_browse: bool = False,
    ) -> List[Tuple[str, Any]]:
        """Build batched query parameters for Prowlarr /api/v1/search."""
        per_indexer_limit = 100
        limit = min(per_indexer_limit * max(1, len(indexer_ids)), 1000)
        offset = (page * per_indexer_limit) if page else 0

        params: List[Tuple[str, Any]] = []
        for idx_id in indexer_ids:
            params.append(("indexerIds", int(idx_id)))
        params.append(("type", "search"))
        params.append(("limit", limit))
        params.append(("offset", offset))

        if is_browse or not keyword:
            params.append(("query", ""))
        elif is_imdb_id(keyword):
            imdb_numeric = keyword.strip()[2:] if keyword.strip().startswith("tt") else keyword.strip()
            params.append(("imdbId", imdb_numeric))
        else:
            params.append(("query", keyword))

        for cat_id in categories:
            params.append(("categories", int(cat_id)))
        return params

    async def async_search(
        self,
        keyword: str,
        indexer_ids: List[int],
        categories: List[int],
        page: int = 0,
        is_browse: bool = False,
    ) -> Tuple[List[Dict[str, Any]], Optional[str]]:
        """
        Execute a SINGLE batched HTTP /api/v1/search request across all target indexer_ids.

        Returns:
            (items_list, error_message_or_none)
        """
        if not indexer_ids:
            return [], None

        params = self.build_search_params(
            keyword=keyword,
            indexer_ids=indexer_ids,
            categories=categories,
            page=page,
            is_browse=is_browse,
        )
        query_string = urlencode(params)
        url = f"{self.host}/api/v1/search?{query_string}"
        safe_url = sanitize_url(url, self.api_key)

        try:
            logger.debug(
                f"【{self.plugin_name}】批量请求 Prowlarr API ({len(indexer_ids)} 个索引器): {safe_url}"
            )
            response = await self._async_get(url, timeout=60)
            if response is None:
                msg = "搜索API请求失败：无响应"
                logger.error(f"【{self.plugin_name}】{msg}")
                return [], msg

            if response.status_code != 200:
                detail_msg: Optional[str] = None
                try:
                    err_json = response.json()
                    detail_msg = parse_prowlarr_error(err_json)
                except Exception:
                    detail_msg = None
                msg = detail_msg or f"HTTP {response.status_code}"
                logger.error(
                    f"【{self.plugin_name}】搜索API请求失败：{sanitize_url(msg, self.api_key)}"
                )
                return [], sanitize_url(msg, self.api_key)

            data = response.json()
            if isinstance(data, dict):
                err_msg = parse_prowlarr_error(data) or "API返回非列表格式"
                logger.warning(f"【{self.plugin_name}】搜索失败：{err_msg}")
                return [], err_msg

            if not isinstance(data, list):
                msg = f"API返回格式错误：期望列表，得到 {type(data).__name__}"
                logger.error(f"【{self.plugin_name}】{msg}")
                return [], msg

            logger.debug(f"【{self.plugin_name}】批量搜索返回 {len(data)} 条原始结果")
            return data, None
        except Exception as exc:
            err_msg = sanitize_url(exc, self.api_key)
            logger.error(f"【{self.plugin_name}】搜索API异常：{err_msg}")
            return [], err_msg
