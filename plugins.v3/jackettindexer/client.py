# -*- coding: utf-8 -*-
"""
Async and sync HTTP client for Jackett Torznab API with semaphore concurrency.
"""

import asyncio
import time
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import urlencode, urlparse

from app.schemas.types import MediaType
from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.network import AsyncRequestUtils, RequestUtils

from .parser import (
    is_imdb_id,
    parse_caps_xml,
    parse_categories_from_element,
    parse_indexers_xml,
    parse_jackett_error,
    sanitize_params,
    sanitize_url,
)


class JackettClient:
    """Async-first Jackett Torznab client with Semaphore(6) bounded concurrency."""

    MAX_CONCURRENCY = 6

    def __init__(
        self,
        host: str,
        api_key: str,
        proxy: bool = False,
        plugin_name: str = "Jackett索引器",
    ) -> None:
        self.host = (host or "").strip().rstrip("/")
        self.api_key = (api_key or "").strip()
        self.proxy = bool(proxy)
        self.plugin_name = plugin_name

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

    async def _async_get(
        self,
        url: str,
        params: Optional[Dict[str, Any]] = None,
        timeout: int = 30,
    ) -> Any:
        client = AsyncRequestUtils(
            proxies=self._proxies(),
            timeout=timeout,
        )
        return await client.get_res(url, params=params)

    def _sync_get(
        self,
        url: str,
        params: Optional[Dict[str, Any]] = None,
        timeout: int = 30,
    ) -> Any:
        client = RequestUtils(
            proxies=self._proxies(),
            timeout=timeout,
        )
        return client.get_res(url, params=params)

    async def async_test_connection(
        self,
    ) -> Tuple[bool, str, Optional[int], int, Optional[str]]:
        """
        Test Jackett connectivity and API key via configured indexers endpoint.

        Returns:
            (success, message, latency_ms, configured_indexer_count, version)
        """
        host_err = self.validate_host(self.host)
        if host_err:
            return False, host_err, None, 0, None
        if not self.api_key:
            return False, "缺少 API 密钥", None, 0, None

        url = f"{self.host}/api/v2.0/indexers/all/results/torznab/api"
        params = {
            "apikey": self.api_key,
            "t": "indexers",
            "configured": "true",
        }
        started = time.perf_counter()
        try:
            response = await self._async_get(url, params=params, timeout=20)
            latency_ms = int((time.perf_counter() - started) * 1000)

            if response is None:
                return False, "连接失败：服务器无响应，请检查地址与网络", latency_ms, 0, None

            status_code = getattr(response, "status_code", 0)
            if status_code in (401, 403):
                return False, f"认证失败：API 密钥无效 (HTTP {status_code})", latency_ms, 0, None
            if status_code != 200:
                return False, f"连接失败：HTTP {status_code}", latency_ms, 0, None

            indexers, err_msg = parse_indexers_xml(response.text, self.plugin_name)
            if err_msg:
                return False, f"认证或协议错误：{sanitize_url(err_msg, self.api_key)}", latency_ms, 0, None

            return (
                True,
                f"连接成功 (已配置 {len(indexers)} 个索引器)",
                latency_ms,
                len(indexers),
                None,
            )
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
        """Fetch configured indexers list from Jackett Torznab API."""
        url = f"{self.host}/api/v2.0/indexers/all/results/torznab/api"
        params = {
            "apikey": self.api_key,
            "t": "indexers",
            "configured": "true",
        }
        safe_url = sanitize_url(f"{url}?{urlencode(params)}", self.api_key)
        try:
            logger.debug(f"【{self.plugin_name}】正在获取索引器列表：{safe_url}")
            response = await self._async_get(url, params=params, timeout=30)
            if response is None:
                logger.error(f"【{self.plugin_name}】API请求失败：无响应")
                return []
            if response.status_code != 200:
                logger.error(f"【{self.plugin_name}】API请求失败：HTTP {response.status_code}")
                return []
            indexers, err = parse_indexers_xml(response.text, self.plugin_name)
            if err:
                return []
            logger.info(f"【{self.plugin_name}】获取到 {len(indexers)} 个已配置的索引器")
            return indexers
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】获取索引器列表异常：{sanitize_url(exc, self.api_key)}"
            )
            return []

    async def async_get_indexer_caps(
        self,
        indexer_id: str,
        music_enable: Optional[bool] = None,
    ) -> Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]:
        """Fetch Torznab caps XML for a single Jackett indexer."""
        url = f"{self.host}/api/v2.0/indexers/{indexer_id}/results/torznab/api"
        params = {
            "apikey": self.api_key,
            "t": "caps",
        }
        try:
            response = await self._async_get(url, params=params, timeout=15)
            if response is None or response.status_code != 200:
                logger.debug(f"【{self.plugin_name}】无法获取索引器 {indexer_id} 的分类信息")
                return None, False, False
            return parse_caps_xml(response.text, music_enable=music_enable)
        except Exception as exc:
            logger.debug(
                f"【{self.plugin_name}】获取索引器 {indexer_id} 分类异常：{sanitize_url(exc, self.api_key)}"
            )
            return None, False, False

    async def async_get_indexers_with_caps(
        self,
        music_enable: Optional[bool] = None,
        concurrency: int = MAX_CONCURRENCY,
    ) -> List[Tuple[Dict[str, Any], Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]]]:
        """
        Fetch configured indexers and resolve capabilities concurrently
        bounded by asyncio.Semaphore(6).
        """
        indexers = await self.async_get_indexers()
        if not indexers:
            return []

        sem = asyncio.Semaphore(concurrency)

        async def resolve_one(
            idx_data: Dict[str, Any]
        ) -> Tuple[Dict[str, Any], Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]]:
            inline_caps = idx_data.pop("_inline_caps", None)
            if inline_caps is not None:
                parsed = parse_categories_from_element(inline_caps, music_enable=music_enable)
                if parsed[0] or parsed[1] or parsed[2]:
                    return idx_data, parsed
            async with sem:
                caps = await self.async_get_indexer_caps(
                    str(idx_data.get("id") or ""),
                    music_enable=music_enable,
                )
            return idx_data, caps

        resolved = await asyncio.gather(
            *(resolve_one(idx) for idx in indexers),
            return_exceptions=True,
        )
        pairs: List[
            Tuple[Dict[str, Any], Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]]
        ] = []
        for idx_data, item in zip(indexers, resolved):
            if isinstance(item, BaseException):
                logger.error(
                    f"【{self.plugin_name}】获取索引器分类失败：{sanitize_url(item, self.api_key)}"
                )
                pairs.append((idx_data, (None, False, False)))
            else:
                pairs.append(item)
        return pairs

    def build_search_param_variants(
        self,
        keyword: str,
        categories: List[int],
        mtype: Optional[MediaType] = None,
        page: int = 0,
        is_browse: bool = False,
    ) -> List[Dict[str, Any]]:
        """
        Build Torznab search query dict(s).
        For IMDb ID without explicit mtype, queries both movie and tvsearch.
        """
        base: Dict[str, Any] = {
            "apikey": self.api_key,
            "limit": 100,
            "offset": page * 100 if page else 0,
        }
        if categories:
            base["cat"] = ",".join(map(str, categories))

        if is_browse or not keyword:
            return [{**base, "t": "search", "q": ""}]

        if is_imdb_id(keyword):
            imdb_num = keyword.strip()[2:] if keyword.strip().startswith("tt") else keyword.strip()
            if mtype == MediaType.TV:
                return [{**base, "t": "tvsearch", "imdbid": imdb_num}]
            if mtype == MediaType.MOVIE:
                return [{**base, "t": "movie", "imdbid": imdb_num}]
            return [
                {**base, "t": "movie", "imdbid": imdb_num},
                {**base, "t": "tvsearch", "imdbid": imdb_num},
            ]

        return [{**base, "t": "search", "q": keyword}]

    async def async_search_indexer(
        self,
        indexer_id: str,
        params: Dict[str, Any],
    ) -> Optional[str]:
        """Execute a single Torznab search request against one Jackett indexer."""
        url = f"{self.host}/api/v2.0/indexers/{indexer_id}/results/torznab/api"
        safe_url = sanitize_url(f"{url}?{urlencode(params)}", self.api_key)
        try:
            logger.debug(
                f"【{self.plugin_name}】正在搜索 Jackett 索引器 [{indexer_id}]: {safe_url} | params={sanitize_params(params)}"
            )
            response = await self._async_get(url, params=params, timeout=60)
            if response is None:
                logger.error(f"【{self.plugin_name}】索引器 [{indexer_id}] 搜索失败：无响应")
                return None
            if response.status_code != 200:
                logger.error(
                    f"【{self.plugin_name}】索引器 [{indexer_id}] 搜索失败：HTTP {response.status_code}"
                )
                return None
            xml_content = getattr(response, "text", None)
            if not xml_content or not isinstance(xml_content, str):
                return None
            err_msg = parse_jackett_error(xml_content)
            if err_msg:
                logger.warning(
                    f"【{self.plugin_name}】索引器 [{indexer_id}] 搜索失败：{sanitize_url(err_msg, self.api_key)}"
                )
                return None
            return xml_content
        except Exception as exc:
            logger.error(
                f"【{self.plugin_name}】索引器 [{indexer_id}] 搜索异常：{sanitize_url(exc, self.api_key)}"
            )
            return None

    async def async_search_batch(
        self,
        jobs: List[Tuple[str, Dict[str, Any]]],
        concurrency: int = MAX_CONCURRENCY,
    ) -> List[Tuple[str, Optional[str]]]:
        """
        Execute concurrent Jackett Torznab requests bounded by asyncio.Semaphore(6)
        using asyncio.gather(..., return_exceptions=True).
        """
        if not jobs:
            return []

        sem = asyncio.Semaphore(concurrency)

        async def run_one(indexer_id: str, params: Dict[str, Any]) -> Tuple[str, Optional[str]]:
            async with sem:
                xml_text = await self.async_search_indexer(indexer_id, params)
            return indexer_id, xml_text

        outcomes = await asyncio.gather(
            *(run_one(idx_id, p) for idx_id, p in jobs),
            return_exceptions=True,
        )
        results: List[Tuple[str, Optional[str]]] = []
        for (idx_id, _p), outcome in zip(jobs, outcomes):
            if isinstance(outcome, BaseException):
                logger.error(
                    f"【{self.plugin_name}】索引器 [{idx_id}] 并发任务异常：{sanitize_url(outcome, self.api_key)}"
                )
                results.append((idx_id, None))
            else:
                results.append(outcome)
        return results
