# -*- coding: utf-8 -*-
"""
FastAPI endpoints for ProwlarrIndexer V3 plugin.
"""

import asyncio
from datetime import datetime
from typing import TYPE_CHECKING, Any, Dict, List, Optional

from fastapi import Body, Depends, HTTPException, Query

from app import schemas
from app.db.oper.site import SiteOper
from app.db.oper.user import UserOper
from app.schemas.types import MediaType
from app.sdk.logging import logger
from app.sdk.security import verify_token

from .client import ProwlarrClient
from .models import (
    CategoryCoverage,
    ConnectionTestData,
    IndexerInfo,
    IndexerMatrixItem,
    PluginStatusData,
    RssUrlData,
    SyncIndexersData,
    SyncSitesData,
    SyncSitesRequest,
    TestConnectionRequest,
    TorrentResultItem,
    TrialSearchData,
    TrialSearchRequest,
)
from .parser import (
    build_rss_url,
    extract_indexer_id,
    get_site_attr,
    is_english_keyword,
    is_imdb_id,
    is_music_enabled,
    sanitize_url,
)

if TYPE_CHECKING:
    from . import ProwlarrIndexer


async def require_superuser(
    token_data: Any = Depends(verify_token),
) -> Any:
    """Verify Bearer JWT belongs to an active system superuser."""
    if token_data is None:
        raise HTTPException(status_code=401, detail="未授权访问")

    user_id = getattr(token_data, "userid", None) or getattr(token_data, "sub", None)
    username = getattr(token_data, "username", None)

    user = None
    user_oper = UserOper()
    if user_id is not None and str(user_id).strip().isdigit():
        uid = int(str(user_id).strip())
        if hasattr(user_oper, "async_get_by_id"):
            user = await user_oper.async_get_by_id(uid)
        else:
            user = await asyncio.to_thread(user_oper.get_by_id, uid)
    elif username:
        if hasattr(user_oper, "async_get_by_name"):
            user = await user_oper.async_get_by_name(str(username))
        else:
            user = await asyncio.to_thread(user_oper.get_by_name, str(username))

    if not user:
        raise HTTPException(status_code=403, detail="用户不存在或无管理员权限")
    if hasattr(user, "is_active") and not user.is_active:
        raise HTTPException(status_code=403, detail="当前用户已被禁用")
    if not getattr(user, "is_superuser", False):
        raise HTTPException(status_code=403, detail="仅系统管理员可执行此操作")
    return user


class ProwlarrApi:
    """Route handler adapter bound to a specific ProwlarrIndexer plugin instance."""

    def __init__(self, plugin: "ProwlarrIndexer") -> None:
        self._plugin = plugin

    @staticmethod
    async def _list_db_sites() -> List[Any]:
        oper = SiteOper()
        if hasattr(oper, "async_list"):
            return list(await oper.async_list() or [])
        return list(await asyncio.to_thread(oper.list) or [])

    @staticmethod
    def _build_db_site_map(sites: List[Any]) -> Dict[int, Any]:
        mapping: Dict[int, Any] = {}
        for site in sites:
            idx_id = extract_indexer_id(site)
            if idx_id is not None and idx_id not in mapping:
                mapping[idx_id] = site
        return mapping

    async def get_status(
        self,
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[PluginStatusData]:
        """Return live plugin status, site sync coverage, and indexer matrix."""
        music_on = is_music_enabled()
        db_sites = await self._list_db_sites()
        site_map = self._build_db_site_map(db_sites)

        raw_indexers = self._plugin.get_indexers()
        matrix: List[IndexerMatrixItem] = []
        movie_count = 0
        tv_count = 0
        music_count = 0
        synced_count = 0

        for idx in raw_indexers:
            idx_id = extract_indexer_id(idx)
            if idx_id is None:
                continue
            raw_cat = idx.get("category") or {}
            filtered_cat: Dict[str, Any] = {}
            cats: List[str] = []
            if raw_cat.get("movie"):
                filtered_cat["movie"] = raw_cat["movie"]
                cats.append("movie")
                movie_count += 1
            if raw_cat.get("tv"):
                filtered_cat["tv"] = raw_cat["tv"]
                cats.append("tv")
                tv_count += 1
            if music_on and raw_cat.get("music"):
                filtered_cat["music"] = raw_cat["music"]
                cats.append("music")
                music_count += 1

            if not cats:
                continue

            site_name = str(idx.get("name") or "")
            prefix = f"{self._plugin.plugin_name}-"
            short_name = site_name[len(prefix) :] if site_name.startswith(prefix) else site_name

            db_site = site_map.get(idx_id)
            synced = db_site is not None
            if synced:
                synced_count += 1

            matrix.append(
                IndexerMatrixItem(
                    indexer_id=str(idx_id),
                    name=short_name,
                    site_name=site_name,
                    domain=str(idx.get("domain") or ""),
                    privacy=str(idx.get("privacy") or "private"),
                    categories=cats,
                    category_detail=filtered_cat,
                    synced=synced,
                    site_id=get_site_attr(db_site, "id"),
                    site_active=get_site_attr(db_site, "is_active"),
                    has_rss=bool(self._plugin._host and self._plugin._api_key),
                )
            )

        last_update_str = (
            self._plugin._last_update.strftime("%Y-%m-%d %H:%M:%S")
            if isinstance(self._plugin._last_update, datetime)
            else None
        )

        data = PluginStatusData(
            enabled=bool(self._plugin.get_state()),
            host=sanitize_url(self._plugin._host, self._plugin._api_key),
            has_api_key=bool(self._plugin._api_key),
            proxy=bool(self._plugin._proxy),
            cron=self._plugin._cron or "0 0 */12 * *",
            online=self._plugin._last_online,
            latency_ms=self._plugin._last_latency_ms,
            last_update=last_update_str,
            music_enable=music_on,
            total_indexers=len(matrix),
            synced_sites=synced_count,
            category_counts=CategoryCoverage(
                movie=movie_count,
                tv=tv_count,
                music=music_count,
            ),
            indexers=matrix,
        )
        return schemas.Response(success=True, message="获取状态成功", data=data)

    async def post_test_connection(
        self,
        payload: Optional[TestConnectionRequest] = Body(default=None),
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[ConnectionTestData]:
        """Test Prowlarr connectivity with optional unsaved form overrides."""
        req_host = (payload.host if payload and payload.host is not None else self._plugin._host).strip().rstrip("/")
        req_proxy = payload.proxy if payload and payload.proxy is not None else self._plugin._proxy

        req_key = ""
        if payload and payload.api_key:
            req_key = payload.api_key.strip()
        elif not payload or not payload.host or req_host == self._plugin._host:
            req_key = self._plugin._api_key

        client = ProwlarrClient(
            host=req_host,
            api_key=req_key,
            proxy=bool(req_proxy),
            plugin_name=self._plugin.plugin_name,
        )
        ok, msg, latency_ms, idx_count, version = await client.async_test_connection()

        if req_host == self._plugin._host:
            self._plugin._last_online = ok
            self._plugin._last_latency_ms = latency_ms

        return schemas.Response(
            success=ok,
            message=msg,
            data=ConnectionTestData(
                online=ok,
                latency_ms=latency_ms,
                indexer_count=idx_count,
                version=version,
            ),
        )

    async def post_sync_indexers(
        self,
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[SyncIndexersData]:
        """Trigger an immediate async indexer sync from Prowlarr."""
        if not self._plugin._host or not self._plugin._api_key:
            return schemas.Response(
                success=False,
                message="请先配置并保存 Prowlarr 服务器地址和 API 密钥",
                data=SyncIndexersData(),
            )

        ok, stats = await self._plugin.async_sync_indexers()
        last_update_str = (
            self._plugin._last_update.strftime("%Y-%m-%d %H:%M:%S")
            if isinstance(self._plugin._last_update, datetime)
            else None
        )
        data = SyncIndexersData(
            total=stats.get("total", 0),
            filtered_public=stats.get("filtered_public", 0),
            filtered_xxx=stats.get("filtered_xxx", 0),
            filtered_music=stats.get("filtered_music", 0),
            last_update=last_update_str,
        )
        msg = (
            f"索引器同步完成：共 {data.total} 个可用站点"
            if ok
            else "索引器同步失败，请检查服务器连接与日志"
        )
        return schemas.Response(success=ok, message=msg, data=data)

    async def post_sync_sites(
        self,
        payload: Optional[SyncSitesRequest] = Body(default=None),
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[SyncSitesData]:
        """Sync selected or all Prowlarr indexers into MoviePilot site management."""
        target_ids: Optional[List[int]] = None
        if payload and payload.indexer_ids:
            target_ids = []
            for raw_id in payload.indexer_ids:
                text = str(raw_id).strip()
                if text.isdigit():
                    target_ids.append(int(text))
            if not target_ids:
                return schemas.Response(
                    success=False,
                    message="未提供有效的索引器 ID",
                    data=SyncSitesData(),
                )

        result = await self._plugin.async_sync_sites_to_db(target_ids=target_ids)
        data = SyncSitesData(
            added=result.get("added", 0),
            skipped=result.get("skipped", 0),
            failed=result.get("failed", 0),
            synced_domains=result.get("synced_domains", []),
        )
        msg = f"站点同步完成：新增 {data.added} 个，已存在 {data.skipped} 个"
        if data.failed:
            msg += f"，失败 {data.failed} 个"
        return schemas.Response(
            success=(data.failed == 0),
            message=msg,
            data=data,
        )

    async def get_rss_url(
        self,
        indexer_id: str = Query(..., description="Prowlarr 索引器 ID"),
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[RssUrlData]:
        """Return authenticated Torznab RSS URL for clipboard copy (superuser only)."""
        raw_id = str(indexer_id).strip()
        if not raw_id.isdigit():
            return schemas.Response(
                success=False,
                message="无效的 Prowlarr 索引器 ID",
                data=None,
            )
        if not self._plugin._host or not self._plugin._api_key:
            return schemas.Response(
                success=False,
                message="Prowlarr 服务器地址或 API 密钥未配置",
                data=None,
            )

        idx_int = int(raw_id)
        category = None
        for idx in self._plugin.get_indexers():
            if extract_indexer_id(idx) == idx_int:
                category = idx.get("category")
                break

        rss_url = build_rss_url(
            host=self._plugin._host,
            api_key=self._plugin._api_key,
            indexer_id=idx_int,
            category=category,
        )
        return schemas.Response(
            success=True,
            message="获取 RSS 地址成功",
            data=RssUrlData(indexer_id=str(idx_int), rss_url=rss_url),
        )

    async def post_trial_search(
        self,
        payload: TrialSearchRequest = Body(...),
        _user: Any = Depends(require_superuser),
    ) -> schemas.Response[TrialSearchData]:
        """Execute an interactive trial search in the workbench sandbox."""
        keyword = payload.keyword.strip()
        if not keyword:
            return schemas.Response(
                success=False,
                message="请输入搜索关键词或 IMDb ID",
                data=TrialSearchData(keyword=""),
            )
        if not self._plugin.get_state():
            return schemas.Response(
                success=False,
                message="插件未启用，请先保存并启用插件",
                data=TrialSearchData(keyword=keyword),
            )
        if not is_imdb_id(keyword) and not is_english_keyword(keyword):
            return schemas.Response(
                success=False,
                message="Prowlarr 试搜仅支持英文关键词或 IMDb ID (如 tt0133093)",
                data=TrialSearchData(keyword=keyword),
            )

        target_indexer_id: Optional[int] = None
        if payload.indexer_id and str(payload.indexer_id).strip():
            raw_id = str(payload.indexer_id).strip()
            if not raw_id.isdigit():
                return schemas.Response(
                    success=False,
                    message="指定的索引器 ID 无效",
                    data=TrialSearchData(keyword=keyword),
                )
            target_indexer_id = int(raw_id)

        results = await self._plugin.async_api_search(
            keyword=keyword,
            indexer_id=target_indexer_id,
            mtype=payload.mtype,
            page=payload.page,
        )
        items = [TorrentResultItem(**item) for item in results]
        return schemas.Response(
            success=True,
            message=f"试搜完成，共返回 {len(items)} 条结果",
            data=TrialSearchData(
                keyword=keyword,
                effective_keyword=keyword,
                total=len(items),
                items=items,
            ),
        )

    async def get_search(
        self,
        keyword: str = Query(..., min_length=1, description="搜索关键词或 IMDb ID"),
        indexer_id: Optional[int] = Query(default=None, description="指定索引器 ID"),
        mtype: Optional[str] = Query(default=None, description="媒体类型: movie/tv/music"),
        page: int = Query(default=0, ge=0, description="分页页码"),
    ) -> schemas.Response[List[TorrentResultItem]]:
        """External API key authenticated torrent search endpoint."""
        if not self._plugin.get_state():
            return schemas.Response(
                success=False,
                message="ProwlarrIndexer 插件未启用",
                data=[],
            )
        results = await self._plugin.async_api_search(
            keyword=keyword,
            indexer_id=indexer_id,
            mtype=mtype,
            page=page,
        )
        items = [TorrentResultItem(**item) for item in results]
        return schemas.Response(
            success=True,
            message=f"搜索完成，共 {len(items)} 条结果",
            data=items,
        )

    async def get_indexers(self) -> schemas.Response[List[IndexerInfo]]:
        """External API key authenticated indexer list endpoint (sanitized)."""
        raw = self._plugin.get_indexers()
        items = [IndexerInfo(**item) for item in raw]
        return schemas.Response(
            success=True,
            message=f"共 {len(items)} 个索引器",
            data=items,
        )

    def get_routes(self) -> List[Dict[str, Any]]:
        """Return V3 get_api() route declarations."""
        return [
            {
                "path": "/status",
                "endpoint": self.get_status,
                "methods": ["GET"],
                "auth": "bear",
                "response_model": schemas.Response[PluginStatusData],
                "summary": "获取 Prowlarr 插件运行状态与索引器矩阵",
                "description": "返回连接状态、站点管理同步覆盖率及脱敏索引器列表",
            },
            {
                "path": "/test_connection",
                "endpoint": self.post_test_connection,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[ConnectionTestData],
                "summary": "测试 Prowlarr 连接",
                "description": "测试当前或表单提供的 Prowlarr 地址与 API 密钥连通性",
            },
            {
                "path": "/sync_indexers",
                "endpoint": self.post_sync_indexers,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[SyncIndexersData],
                "summary": "立即同步 Prowlarr 索引器",
                "description": "从 Prowlarr 拉取并刷新索引器列表与分类映射",
            },
            {
                "path": "/sync_sites",
                "endpoint": self.post_sync_sites,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[SyncSitesData],
                "summary": "同步索引器到站点管理",
                "description": "将指定或全部 Prowlarr 索引器注册至系统站点管理",
            },
            {
                "path": "/rss_url",
                "endpoint": self.get_rss_url,
                "methods": ["GET"],
                "auth": "bear",
                "response_model": schemas.Response[RssUrlData],
                "summary": "获取索引器 RSS 订阅地址",
                "description": "仅限管理员通过登录态按需获取用于剪贴板复制的 RSS 地址",
            },
            {
                "path": "/trial_search",
                "endpoint": self.post_trial_search,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[TrialSearchData],
                "summary": "工作台实时试搜",
                "description": "在工作台沙盒中针对指定或全部 Prowlarr 索引器执行测试搜索",
            },
            {
                "path": "/search",
                "endpoint": self.get_search,
                "methods": ["GET"],
                "auth": "apikey",
                "response_model": schemas.Response[List[TorrentResultItem]],
                "summary": "搜索种子资源",
                "description": "通过 Prowlarr 搜索种子资源。参数：keyword(必填), indexer_id(可选), mtype(可选), page(可选)",
            },
            {
                "path": "/indexers",
                "endpoint": self.get_indexers,
                "methods": ["GET"],
                "auth": "apikey",
                "response_model": schemas.Response[List[IndexerInfo]],
                "summary": "获取索引器列表",
                "description": "返回所有已同步的 Prowlarr 索引器（不含敏感凭据）",
            },
        ]
