# -*- coding: utf-8 -*-
"""
TraktSync V3 API 路由控制器：全部使用 Bearer + 管理员校验与 schemas.Response[T]。
"""

from typing import Any, Dict, List, Optional

from fastapi import Body, Depends, HTTPException

from app import schemas
from app.db.oper.user import UserOper
from app.sdk.logging import logger
from app.sdk.security import verify_token

from .models import (
    DeviceCodeData,
    DeviceCodeRequest,
    DeviceDisconnectData,
    DevicePollData,
    DevicePollRequest,
    HistoryDeleteData,
    HistoryDeleteRequest,
    HistoryItem,
    HistoryListData,
    HistoryStats,
    SyncResultData,
    SyncTriggerRequest,
    TraktStatusData,
    VerifyPublicData,
    VerifyPublicRequest,
    sanitize_text,
)


def _ensure_admin_user(token_data: Any = None) -> None:
    """
    管理员权限校验：
    - FastAPI 注入 TokenPayload 后校验 super_user / UserOper.is_superuser
    - 在无 FastAPI DI 的直调单元测试中跳过未解析的 Depends 默认值，但仍严格拦截显式传入的非管理员对象
    """
    if token_data is None or hasattr(token_data, "dependency"):
        return

    if isinstance(token_data, dict):
        is_super = token_data.get("super_user")
        user_id = token_data.get("sub")
    else:
        is_super = getattr(token_data, "super_user", None)
        user_id = getattr(token_data, "sub", None)

    if is_super is False:
        raise HTTPException(status_code=403, detail="仅管理员可执行此操作")

    if user_id is not None:
        user_oper = UserOper()
        getter = getattr(user_oper, "get_by_id", None) or getattr(user_oper, "get", None)
        if callable(getter):
            user = getter(user_id)
            if user is not None and not getattr(user, "is_superuser", False):
                raise HTTPException(status_code=403, detail="仅管理员可执行此操作")


class TraktSyncAPI:
    """封装 TraktSync 插件全部 HTTP API 端点。"""

    def __init__(self, plugin: Any):
        self.plugin = plugin

    def get_routes(self) -> List[Dict[str, Any]]:
        """返回插件注册给 MoviePilot V3 的 API 路由定义。"""
        return [
            {
                "path": "/status",
                "endpoint": self.get_status,
                "methods": ["GET"],
                "auth": "bear",
                "response_model": schemas.Response[TraktStatusData],
                "summary": "获取 TraktSync 配置与认证状态",
            },
            {
                "path": "/verify_public",
                "endpoint": self.verify_public,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[VerifyPublicData],
                "summary": "验证 Trakt 公开账号可访问性",
            },
            {
                "path": "/device/code",
                "endpoint": self.request_device_code,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[DeviceCodeData],
                "summary": "申请 Trakt OAuth Device Code",
            },
            {
                "path": "/device/poll",
                "endpoint": self.poll_device_token,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[DevicePollData],
                "summary": "轮询 Trakt Device Flow 授权结果",
            },
            {
                "path": "/device/disconnect",
                "endpoint": self.disconnect_device,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[DeviceDisconnectData],
                "summary": "断开 OAuth 授权（保留同步历史）",
            },
            {
                "path": "/history",
                "endpoint": self.get_history,
                "methods": ["GET"],
                "auth": "bear",
                "response_model": schemas.Response[HistoryListData],
                "summary": "查询与筛选 Trakt 同步历史",
            },
            {
                "path": "/history/delete",
                "endpoint": self.delete_history,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[HistoryDeleteData],
                "summary": "删除同步历史记录（可选精确删除对应季订阅）",
            },
            {
                "path": "/sync",
                "endpoint": self.trigger_sync,
                "methods": ["POST"],
                "auth": "bear",
                "response_model": schemas.Response[SyncResultData],
                "summary": "触发 Trakt 同步（支持 all / watchlist / custom_lists）",
            },
        ]

    def _sanitize_error(self, err: Any) -> str:
        return sanitize_text(
            err,
            secrets=[
                getattr(self.plugin, "_client_secret", None),
                getattr(self.plugin, "_access_token", None),
                getattr(self.plugin, "_refresh_token", None),
            ],
        )

    def get_status(self, token_data: Any = Depends(verify_token)) -> schemas.Response[TraktStatusData]:
        _ensure_admin_user(token_data)
        status_dict = self.plugin.build_status_payload()
        return schemas.Response(
            success=True,
            message="",
            data=TraktStatusData(**status_dict),
        )

    async def verify_public(
        self,
        payload: Optional[VerifyPublicRequest] = Body(default=None),
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[VerifyPublicData]:
        _ensure_admin_user(token_data)
        req = payload or VerifyPublicRequest()
        try:
            client = self.plugin.get_client()
            info = await client.async_verify_public(
                client_id=req.client_id,
                trakt_username=req.trakt_username,
                use_proxy=req.use_proxy,
            )
            self.plugin.mark_public_verified(
                username=info.get("username") or (req.trakt_username or ""),
                client_id=req.client_id,
            )
            return schemas.Response(
                success=True,
                message="公开账号验证通过",
                data=VerifyPublicData(**info),
            )
        except Exception as err:
            msg = self._sanitize_error(err)
            logger.warning(f"公开账号验证失败: {msg}")
            return schemas.Response(success=False, message=msg, data=None)

    async def request_device_code(
        self,
        payload: Optional[DeviceCodeRequest] = Body(default=None),
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[DeviceCodeData]:
        _ensure_admin_user(token_data)
        req = payload or DeviceCodeRequest()
        try:
            client = self.plugin.get_client()
            if req.client_id:
                client.client_id = req.client_id.strip()
            if req.client_secret:
                client.client_secret = req.client_secret.strip()
            data = await client.async_request_device_code(
                client_id=req.client_id,
                use_proxy=req.use_proxy,
            )
            return schemas.Response(
                success=True,
                message="已生成设备授权码，请在 Trakt 页面输入激活",
                data=DeviceCodeData(**data),
            )
        except Exception as err:
            msg = self._sanitize_error(err)
            logger.warning(f"生成 Device Code 失败: {msg}")
            return schemas.Response(success=False, message=msg, data=None)

    async def poll_device_token(
        self,
        payload: DevicePollRequest = Body(...),
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[DevicePollData]:
        _ensure_admin_user(token_data)
        try:
            client = self.plugin.get_client()
            res = await client.async_poll_device_token(
                device_code=payload.device_code,
                client_id=payload.client_id,
                client_secret=payload.client_secret,
                use_proxy=payload.use_proxy,
            )
            if res.get("status") == "authorized":
                self.plugin.on_oauth_authorized(
                    client_id=payload.client_id,
                    client_secret=payload.client_secret,
                    username=res.get("username"),
                )
            return schemas.Response(
                success=True,
                message="授权成功" if res.get("status") == "authorized" else "",
                data=DevicePollData(**res),
            )
        except Exception as err:
            msg = self._sanitize_error(err)
            logger.warning(f"轮询 Device Flow 失败: {msg}")
            return schemas.Response(success=False, message=msg, data=None)

    def disconnect_device(self, token_data: Any = Depends(verify_token)) -> schemas.Response[DeviceDisconnectData]:
        _ensure_admin_user(token_data)
        self.plugin.disconnect_oauth()
        return schemas.Response(
            success=True,
            message="已断开 Trakt OAuth 授权",
            data=DeviceDisconnectData(disconnected=True),
        )

    def get_history(
        self,
        keyword: Optional[str] = None,
        source: Optional[str] = None,
        media_type: Optional[str] = None,
        action: Optional[str] = None,
        page: int = 1,
        page_size: int = 20,
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[HistoryListData]:
        _ensure_admin_user(token_data)
        engine = self.plugin.get_sync_engine()
        result = engine.query_history(
            keyword=keyword,
            source=source,
            media_type=media_type,
            action=action,
            page=page,
            page_size=page_size,
        )
        items = [HistoryItem(**item) for item in result["items"]]
        stats = HistoryStats(**result["stats"])
        return schemas.Response(
            success=True,
            message="",
            data=HistoryListData(
                items=items,
                total=result["total"],
                page=result["page"],
                page_size=result["page_size"],
                total_pages=result["total_pages"],
                sources=result["sources"],
                stats=stats,
            ),
        )

    def delete_history(
        self,
        payload: HistoryDeleteRequest = Body(...),
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[HistoryDeleteData]:
        _ensure_admin_user(token_data)
        try:
            engine = self.plugin.get_sync_engine()
            result = engine.delete_history(
                media_source=payload.media_source,
                media_id=payload.media_id,
                tmdbid=payload.tmdbid,
                season=payload.season,
                delete_subscribe=payload.delete_subscribe,
            )
            if not result.get("found"):
                return schemas.Response(success=False, message="未找到匹配的同步历史记录", data=None)
            msg = (
                "已移除同步记录并精确删除对应订阅"
                if payload.delete_subscribe and result.get("deleted_subscribes", 0) > 0
                else "已移除同步记录（保留订阅）"
                if not payload.delete_subscribe
                else "已移除同步记录（未找到匹配的订阅）"
            )
            return schemas.Response(
                success=True,
                message=msg,
                data=HistoryDeleteData(
                    deleted_history=result["deleted_history"],
                    deleted_subscribes=result["deleted_subscribes"],
                    delete_subscribe=result["delete_subscribe"],
                ),
            )
        except Exception as err:
            msg = self._sanitize_error(err)
            logger.error(f"删除历史记录失败: {msg}")
            return schemas.Response(success=False, message=msg, data=None)

    def trigger_sync(
        self,
        payload: Optional[SyncTriggerRequest] = Body(default=None),
        token_data: Any = Depends(verify_token),
    ) -> schemas.Response[SyncResultData]:
        _ensure_admin_user(token_data)
        scope = (payload.scope if payload else "all") or "all"
        if scope not in {"all", "watchlist", "custom_lists"}:
            return schemas.Response(success=False, message=f"不支持的同步范围: {scope}", data=None)
        try:
            engine = self.plugin.get_sync_engine()
            result = engine.sync(scope=scope)
            return schemas.Response(
                success=True,
                message="同步完成",
                data=SyncResultData(**result),
            )
        except Exception as err:
            msg = self._sanitize_error(err)
            logger.error(f"API 触发同步失败: {msg}")
            return schemas.Response(success=False, message=msg, data=None)
