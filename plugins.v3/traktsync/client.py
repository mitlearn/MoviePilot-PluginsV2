# -*- coding: utf-8 -*-
"""
Trakt API 客户端：支持公开账号模式与 OAuth Device Flow 模式，含 24h 动态并发刷新锁。
"""

import datetime
import threading
import time
from typing import Any, Callable, Dict, List, Optional, Tuple
from urllib.parse import quote

from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.network import AsyncRequestUtils, RequestUtils

from .models import (
    AUTH_MODE_DEVICE,
    AUTH_MODE_PUBLIC,
    TRAKT_ACTIVATE_URL,
    TRAKT_API_BASE,
    TRAKT_API_VERSION,
    sanitize_text,
)


def _parse_iso_utc(value: Optional[str]) -> Optional[datetime.datetime]:
    """将 ISO 时间字符串解析为带 UTC 时区的 datetime。"""
    if not value:
        return None
    try:
        dt = datetime.datetime.fromisoformat(str(value).replace("Z", "+00:00"))
        if dt.tzinfo is None:
            dt = dt.replace(tzinfo=datetime.timezone.utc)
        return dt.astimezone(datetime.timezone.utc)
    except Exception:
        return None


class TraktClient:
    """Trakt API v2 客户端。"""

    def __init__(
        self,
        client_id: str = "",
        client_secret: str = "",
        auth_mode: str = AUTH_MODE_PUBLIC,
        trakt_username: str = "",
        access_token: str = "",
        refresh_token: str = "",
        token_created_at: Optional[float] = None,
        token_expires_in: Optional[int] = None,
        token_expires_at: Optional[datetime.datetime] = None,
        use_proxy: bool = False,
        on_token_updated: Optional[Callable[[Dict[str, Any]], None]] = None,
        on_token_expired_notify: Optional[Callable[[str, str], None]] = None,
    ):
        self.client_id = (client_id or "").strip()
        self.client_secret = (client_secret or "").strip()
        self.auth_mode = auth_mode if auth_mode in {AUTH_MODE_PUBLIC, AUTH_MODE_DEVICE} else AUTH_MODE_PUBLIC
        self.trakt_username = (trakt_username or "").strip()
        self.access_token = (access_token or "").strip()
        self.refresh_token = (refresh_token or "").strip()
        self.token_created_at: Optional[float] = float(token_created_at) if token_created_at is not None else None
        self.token_expires_in: Optional[int] = int(token_expires_in) if token_expires_in is not None else None
        self.token_expires_at: Optional[datetime.datetime] = token_expires_at
        if self.token_expires_at and self.token_expires_at.tzinfo is None:
            self.token_expires_at = self.token_expires_at.replace(tzinfo=datetime.timezone.utc)
        self.use_proxy = bool(use_proxy)
        self.on_token_updated = on_token_updated
        self.on_token_expired_notify = on_token_expired_notify
        self._token_lock = threading.Lock()

    def _secrets(self) -> List[str]:
        return [s for s in (self.client_secret, self.access_token, self.refresh_token) if s]

    def _sanitize(self, text: Any, extra_secrets: Optional[List[str]] = None) -> str:
        secrets = self._secrets()
        if extra_secrets:
            secrets.extend([s for s in extra_secrets if s])
        return sanitize_text(text, secrets=secrets)

    def _get_proxies(self, use_proxy_override: Optional[bool] = None) -> Optional[dict]:
        enabled = self.use_proxy if use_proxy_override is None else bool(use_proxy_override)
        return getattr(settings, "PROXY", None) if enabled else None

    def _build_headers(
        self,
        authenticated: bool = False,
        client_id_override: Optional[str] = None,
        access_token_override: Optional[str] = None,
    ) -> Dict[str, str]:
        cid = (client_id_override if client_id_override is not None else self.client_id).strip()
        headers = {
            "Content-Type": "application/json",
            "trakt-api-version": TRAKT_API_VERSION,
            "trakt-api-key": cid,
        }
        token = (access_token_override if access_token_override is not None else self.access_token).strip()
        if authenticated and token:
            headers["Authorization"] = f"Bearer {token}"
        return headers

    def token_remaining_seconds(self) -> Optional[int]:
        """计算当前 Access Token 距离过期的剩余秒数。"""
        now = time.time()
        if self.token_created_at is not None and self.token_expires_in is not None:
            return int((float(self.token_created_at) + int(self.token_expires_in)) - now)
        if self.token_expires_at is not None:
            dt = self.token_expires_at
            if dt.tzinfo is None:
                dt = dt.replace(tzinfo=datetime.timezone.utc)
            return int(dt.timestamp() - now)
        return None

    def needs_token_refresh(self) -> bool:
        """
        动态判断是否需要刷新 Token：
        剩余时间 < max(3600, int(expires_in * 0.15)) 时刷新（适配 Trakt 24h 令牌）。
        """
        if not self.access_token:
            return True
        expires_in = int(self.token_expires_in or 86400)
        threshold = max(3600, int(expires_in * 0.15))
        remaining = self.token_remaining_seconds()
        if remaining is None:
            return True
        return remaining < threshold

    def is_authenticated(self) -> bool:
        """当前模式下的就绪状态。"""
        if self.auth_mode == AUTH_MODE_PUBLIC:
            return bool(self.client_id and self.trakt_username)
        return bool(self.client_id and self.client_secret and self.refresh_token)

    def _apply_token_payload(self, token_data: Dict[str, Any]) -> Dict[str, Any]:
        """更新内存中的 OAuth Token 状态并触发持久化回调。"""
        access_token = str(token_data.get("access_token") or "").strip()
        new_refresh_token = str(token_data.get("refresh_token") or "").strip()
        created_at_raw = token_data.get("created_at")
        created_at = float(created_at_raw) if created_at_raw is not None else time.time()
        expires_in = int(token_data.get("expires_in") or 86400)
        expires_at = datetime.datetime.fromtimestamp(created_at + expires_in, tz=datetime.timezone.utc)

        if access_token:
            self.access_token = access_token
        if new_refresh_token:
            self.refresh_token = new_refresh_token
        self.token_created_at = created_at
        self.token_expires_in = expires_in
        self.token_expires_at = expires_at

        snapshot = {
            "access_token": self.access_token,
            "refresh_token": self.refresh_token,
            "token_created_at": self.token_created_at,
            "token_expires_in": self.token_expires_in,
            "token_expires_at": expires_at.isoformat(),
        }
        if self.on_token_updated:
            self.on_token_updated(snapshot)
        return snapshot

    def disconnect(self) -> Dict[str, Any]:
        """清除 OAuth 令牌而不影响其他配置或历史记录。"""
        with self._token_lock:
            self.access_token = ""
            self.refresh_token = ""
            self.token_created_at = None
            self.token_expires_in = None
            self.token_expires_at = None
            snapshot = {
                "access_token": "",
                "refresh_token": "",
                "token_created_at": None,
                "token_expires_in": None,
                "token_expires_at": None,
            }
            if self.on_token_updated:
                self.on_token_updated(snapshot)
            return snapshot

    # ── OAuth 令牌刷新（线程安全） ────────────────────────────────

    def refresh_access_token(self, force: bool = False) -> bool:
        """在线程锁保护下按动态阈值刷新 Access Token。"""
        if self.auth_mode != AUTH_MODE_DEVICE:
            return bool(self.client_id and self.trakt_username)

        if not self.client_id or not self.client_secret or not self.refresh_token:
            logger.error("Trakt OAuth 配置不完整，请完成 Device Flow 授权")
            return False

        with self._token_lock:
            if not force and not self.needs_token_refresh():
                logger.debug("Access token 仍在有效窗口内，跳过刷新")
                return True

            logger.info("正在刷新 Trakt access token...")
            try:
                response = RequestUtils(
                    headers={"Content-Type": "application/json"},
                    proxies=self._get_proxies(),
                    timeout=20,
                ).post_res(
                    url=f"{TRAKT_API_BASE}/oauth/token",
                    json={
                        "refresh_token": self.refresh_token,
                        "client_id": self.client_id,
                        "client_secret": self.client_secret,
                        "grant_type": "refresh_token",
                    },
                )

                if not response or response.status_code != 200:
                    status = response.status_code if response else "No response"
                    body_preview = self._sanitize(getattr(response, "text", "")) if response else ""
                    logger.error(f"Trakt Token 刷新失败: {status} {body_preview}".strip())
                    if self.on_token_expired_notify:
                        self.on_token_expired_notify(
                            "Trakt Token 失效",
                            "Access Token 自动刷新失败，请前往 Trakt想看 插件设置页使用 Device Flow 重新授权。",
                        )
                    return False

                snapshot = self._apply_token_payload(response.json() or {})
                logger.info(f"Trakt Access Token 刷新成功，有效期至 {snapshot['token_expires_at']}")
                return True
            except Exception as err:
                logger.error(f"Trakt Token 刷新异常: {self._sanitize(err)}")
                if self.on_token_expired_notify:
                    self.on_token_expired_notify(
                        "Trakt Token 刷新异常",
                        "Access Token 刷新异常，请检查网络或前往插件设置页重新完成 Device Flow 授权。",
                    )
                return False

    def ensure_ready_for_sync(self) -> bool:
        """确保当前认证模式已准备好执行同步。"""
        if self.auth_mode == AUTH_MODE_PUBLIC:
            if not self.client_id or not self.trakt_username:
                logger.error("公开账号模式缺少 Client ID 或 Trakt 用户名")
                return False
            return True

        if not self.client_id or not self.client_secret or not self.refresh_token:
            logger.error("OAuth 模式配置不完整，请检查 Client ID、Client Secret 并完成 Device Flow 授权")
            return False

        return self.refresh_access_token()

    # ── 公开账号校验 ──────────────────────────────────────────────

    def _build_verify_public_request(
        self,
        client_id: Optional[str] = None,
        trakt_username: Optional[str] = None,
    ) -> Tuple[str, str, Dict[str, str]]:
        cid = (client_id if client_id is not None else self.client_id).strip()
        username = (trakt_username if trakt_username is not None else self.trakt_username).strip()
        if not cid:
            raise ValueError("请先填写 Trakt Client ID")
        if not username:
            raise ValueError("请先填写 Trakt 用户名")
        encoded = quote(username, safe="")
        headers = self._build_headers(authenticated=False, client_id_override=cid)
        return cid, encoded, headers

    def _parse_verify_public_response(
        self,
        profile_res: Any,
        watchlist_res: Any,
        username: str,
    ) -> Dict[str, Any]:
        if not profile_res:
            raise RuntimeError("连接 Trakt API 超时或无响应，请检查网络或代理设置")
        if profile_res.status_code == 404:
            raise ValueError(f"Trakt 用户 {username} 不存在")
        if profile_res.status_code in (401, 403):
            raise ValueError("Client ID 无效或无权访问该 Trakt 接口")
        if profile_res.status_code == 429:
            raise RuntimeError("Trakt API 请求过于频繁，请稍后重试")
        if profile_res.status_code != 200:
            raise RuntimeError(f"Trakt 用户校验失败 (HTTP {profile_res.status_code})")

        profile = profile_res.json() or {}
        is_private = bool(profile.get("private", False))
        if is_private:
            raise ValueError(
                "该 Trakt 账号为私密账号（Private），公开模式无法读取 Watchlist；请将 Trakt 隐私改为 Public 或切换 OAuth 模式"
            )

        watchlist_count: Optional[int] = None
        if watchlist_res is not None:
            if watchlist_res.status_code in (401, 403):
                raise ValueError("无法读取该用户的公开 Watchlist，请确认用户隐私设置允许公开访问")
            if watchlist_res.status_code == 200:
                headers = getattr(watchlist_res, "headers", {}) or {}
                item_count = headers.get("X-Pagination-Item-Count") or headers.get("x-pagination-item-count")
                if item_count is not None and str(item_count).isdigit():
                    watchlist_count = int(item_count)

        avatar = None
        images = profile.get("images") or {}
        if isinstance(images, dict):
            avatar = (images.get("avatar") or {}).get("full")

        return {
            "accessible": True,
            "username": profile.get("username") or username,
            "name": profile.get("name") or profile.get("username") or username,
            "is_private": is_private,
            "is_vip": bool(profile.get("vip", False)),
            "avatar": avatar,
            "watchlist_count": watchlist_count,
        }

    def verify_public(
        self,
        client_id: Optional[str] = None,
        trakt_username: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """同步校验 Trakt 公开账号可访问性。"""
        cid, encoded, headers = self._build_verify_public_request(client_id, trakt_username)
        proxies = self._get_proxies(use_proxy)
        req = RequestUtils(headers=headers, proxies=proxies, timeout=15)
        profile_res = req.get_res(url=f"{TRAKT_API_BASE}/users/{encoded}?extended=full")
        watchlist_res = None
        if profile_res and profile_res.status_code == 200:
            watchlist_res = req.get_res(url=f"{TRAKT_API_BASE}/users/{encoded}/watchlist/movies?limit=1")
        return self._parse_verify_public_response(profile_res, watchlist_res, trakt_username or self.trakt_username)

    async def async_verify_public(
        self,
        client_id: Optional[str] = None,
        trakt_username: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """异步校验 Trakt 公开账号可访问性（使用 AsyncRequestUtils）。"""
        cid, encoded, headers = self._build_verify_public_request(client_id, trakt_username)
        proxies = self._get_proxies(use_proxy)
        req = AsyncRequestUtils(headers=headers, proxies=proxies, timeout=15)
        profile_res = await req.get_res(url=f"{TRAKT_API_BASE}/users/{encoded}?extended=full")
        watchlist_res = None
        if profile_res and profile_res.status_code == 200:
            watchlist_res = await req.get_res(url=f"{TRAKT_API_BASE}/users/{encoded}/watchlist/movies?limit=1")
        return self._parse_verify_public_response(profile_res, watchlist_res, trakt_username or self.trakt_username)

    # ── OAuth Device Flow ─────────────────────────────────────────

    def _parse_device_code_response(self, response: Any) -> Dict[str, Any]:
        if not response:
            raise RuntimeError("请求 Trakt Device Code 无响应，请检查网络或代理设置")
        if response.status_code in (401, 403):
            raise ValueError("Client ID 无效，无法生成设备授权码")
        if response.status_code != 200:
            raise RuntimeError(f"获取设备授权码失败 (HTTP {response.status_code})")
        data = response.json() or {}
        if not data.get("device_code") or not data.get("user_code"):
            raise RuntimeError("Trakt 返回的设备码数据不完整")
        return {
            "device_code": data["device_code"],
            "user_code": data["user_code"],
            "verification_url": data.get("verification_url") or TRAKT_ACTIVATE_URL,
            "expires_in": int(data.get("expires_in") or 600),
            "interval": int(data.get("interval") or 5),
        }

    def request_device_code(
        self,
        client_id: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """同步申请 Trakt OAuth Device Code。"""
        cid = (client_id if client_id is not None else self.client_id).strip()
        if not cid:
            raise ValueError("请先填写 Trakt Client ID")
        response = RequestUtils(
            headers={"Content-Type": "application/json"},
            proxies=self._get_proxies(use_proxy),
            timeout=15,
        ).post_res(
            url=f"{TRAKT_API_BASE}/oauth/device/code",
            json={"client_id": cid},
        )
        return self._parse_device_code_response(response)

    async def async_request_device_code(
        self,
        client_id: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """异步申请 Trakt OAuth Device Code。"""
        cid = (client_id if client_id is not None else self.client_id).strip()
        if not cid:
            raise ValueError("请先填写 Trakt Client ID")
        response = await AsyncRequestUtils(
            headers={"Content-Type": "application/json"},
            proxies=self._get_proxies(use_proxy),
            timeout=15,
        ).post_res(
            url=f"{TRAKT_API_BASE}/oauth/device/code",
            json={"client_id": cid},
        )
        return self._parse_device_code_response(response)

    def _handle_poll_response(
        self,
        response: Any,
        cid: str,
        csecret: str,
    ) -> Tuple[Dict[str, Any], Optional[str]]:
        """解析 Device Token 轮询响应，返回 (状态字典, 可选 access_token)。"""
        if not response:
            raise RuntimeError("轮询 Trakt 授权状态无响应")

        code = response.status_code
        if code == 400:
            return {"status": "pending"}, None
        if code == 429:
            headers = getattr(response, "headers", {}) or {}
            retry_after = headers.get("Retry-After") or headers.get("retry-after")
            interval = int(retry_after) if retry_after and str(retry_after).isdigit() else 10
            return {"status": "slow_down", "interval": interval}, None
        if code in (404, 410):
            return {"status": "expired"}, None
        if code == 418:
            return {"status": "denied"}, None
        if code == 409:
            return {"status": "already_used"}, None
        if code != 200:
            detail = self._sanitize(getattr(response, "text", ""), extra_secrets=[csecret])
            raise RuntimeError(f"轮询授权状态异常 (HTTP {code}): {detail}")

        token_data = response.json() or {}
        with self._token_lock:
            self.client_id = cid
            self.client_secret = csecret
            self.auth_mode = AUTH_MODE_DEVICE
            snapshot = self._apply_token_payload(token_data)
        return (
            {
                "status": "authorized",
                "token_expires_at": snapshot["token_expires_at"],
                "token_expires_in": snapshot["token_expires_in"],
            },
            snapshot["access_token"],
        )

    def poll_device_token(
        self,
        device_code: str,
        client_id: Optional[str] = None,
        client_secret: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """同步轮询 Device Flow 授权结果。"""
        cid = (client_id if client_id is not None else self.client_id).strip()
        csecret = (client_secret if client_secret is not None else self.client_secret).strip()
        dcode = (device_code or "").strip()
        if not cid or not csecret or not dcode:
            raise ValueError("Client ID、Client Secret 与 device_code 不能为空")

        proxies = self._get_proxies(use_proxy)
        response = RequestUtils(
            headers={"Content-Type": "application/json"},
            proxies=proxies,
            timeout=15,
        ).post_res(
            url=f"{TRAKT_API_BASE}/oauth/device/token",
            json={
                "code": dcode,
                "client_id": cid,
                "client_secret": csecret,
            },
        )
        result, access_token = self._handle_poll_response(response, cid, csecret)
        if result["status"] == "authorized" and access_token:
            username = self._fetch_authorized_username(cid, access_token, proxies)
            if username:
                self.trakt_username = username
                result["username"] = username
        return result

    async def async_poll_device_token(
        self,
        device_code: str,
        client_id: Optional[str] = None,
        client_secret: Optional[str] = None,
        use_proxy: Optional[bool] = None,
    ) -> Dict[str, Any]:
        """异步轮询 Device Flow 授权结果。"""
        cid = (client_id if client_id is not None else self.client_id).strip()
        csecret = (client_secret if client_secret is not None else self.client_secret).strip()
        dcode = (device_code or "").strip()
        if not cid or not csecret or not dcode:
            raise ValueError("Client ID、Client Secret 与 device_code 不能为空")

        proxies = self._get_proxies(use_proxy)
        response = await AsyncRequestUtils(
            headers={"Content-Type": "application/json"},
            proxies=proxies,
            timeout=15,
        ).post_res(
            url=f"{TRAKT_API_BASE}/oauth/device/token",
            json={
                "code": dcode,
                "client_id": cid,
                "client_secret": csecret,
            },
        )
        result, access_token = self._handle_poll_response(response, cid, csecret)
        if result["status"] == "authorized" and access_token:
            username = await self._async_fetch_authorized_username(cid, access_token, proxies)
            if username:
                self.trakt_username = username
                result["username"] = username
        return result

    def _fetch_authorized_username(self, client_id: str, access_token: str, proxies: Optional[dict]) -> Optional[str]:
        try:
            res = RequestUtils(
                headers=self._build_headers(authenticated=True, client_id_override=client_id, access_token_override=access_token),
                proxies=proxies,
                timeout=10,
            ).get_res(url=f"{TRAKT_API_BASE}/users/me")
            if res and res.status_code == 200:
                return (res.json() or {}).get("username")
        except Exception:
            pass
        return None

    async def _async_fetch_authorized_username(
        self,
        client_id: str,
        access_token: str,
        proxies: Optional[dict],
    ) -> Optional[str]:
        try:
            res = await AsyncRequestUtils(
                headers=self._build_headers(authenticated=True, client_id_override=client_id, access_token_override=access_token),
                proxies=proxies,
                timeout=10,
            ).get_res(url=f"{TRAKT_API_BASE}/users/me")
            if res and res.status_code == 200:
                return (res.json() or {}).get("username")
        except Exception:
            pass
        return None

    # ── Watchlist 与自定义列表读取 ─────────────────────────────────

    def _make_trakt_api_call(
        self,
        url: str,
        desc: str,
        authenticated: bool = False,
    ) -> Optional[List[dict]]:
        """统一的 Trakt GET 列表接口调用，支持 Device 模式 401 刷新重试与日志脱敏。"""
        if authenticated and self.needs_token_refresh():
            if not self.refresh_access_token():
                return None

        try:
            response = RequestUtils(
                headers=self._build_headers(authenticated=authenticated),
                proxies=self._get_proxies(),
                timeout=20,
            ).get_res(url=url)

            if response and response.status_code == 401 and authenticated and self.refresh_token:
                logger.warning(f"获取{desc}返回 401，尝试强制刷新 Token 后重试")
                if self.refresh_access_token(force=True):
                    response = RequestUtils(
                        headers=self._build_headers(authenticated=True),
                        proxies=self._get_proxies(),
                        timeout=20,
                    ).get_res(url=url)

            if not response or response.status_code != 200:
                status = response.status_code if response else "No response"
                logger.error(f"获取{desc}失败: {status}")
                return None

            data = response.json()
            return data if isinstance(data, list) else []
        except Exception as err:
            logger.error(f"获取{desc}异常: {self._sanitize(err)}")
            return None

    def _watchlist_endpoint(self, category: str) -> str:
        if self.auth_mode == AUTH_MODE_PUBLIC:
            encoded = quote(self.trakt_username, safe="")
            return f"{TRAKT_API_BASE}/users/{encoded}/watchlist/{category}"
        return f"{TRAKT_API_BASE}/sync/watchlist/{category}"

    def get_watchlist_movies(self) -> Optional[List[dict]]:
        """获取 Trakt 想看电影列表。"""
        return self._make_trakt_api_call(
            self._watchlist_endpoint("movies"),
            "想看电影",
            authenticated=(self.auth_mode == AUTH_MODE_DEVICE),
        )

    def get_watchlist_shows(self) -> Optional[List[dict]]:
        """获取 Trakt 想看剧集列表（整剧）。"""
        return self._make_trakt_api_call(
            self._watchlist_endpoint("shows"),
            "想看剧集（整剧）",
            authenticated=(self.auth_mode == AUTH_MODE_DEVICE),
        )

    def get_watchlist_seasons(self) -> Optional[List[dict]]:
        """获取 Trakt 想看单季列表。"""
        return self._make_trakt_api_call(
            self._watchlist_endpoint("seasons"),
            "想看单季",
            authenticated=(self.auth_mode == AUTH_MODE_DEVICE),
        )

    def get_custom_list_items(self, username: str, list_id: str) -> Optional[List[dict]]:
        """获取 Trakt 自定义列表内容（公开模式仅需 Client ID）。"""
        encoded_user = quote(username.strip(), safe="")
        encoded_list = quote(list_id.strip(), safe="")
        url = f"{TRAKT_API_BASE}/users/{encoded_user}/lists/{encoded_list}/items"
        use_auth = self.auth_mode == AUTH_MODE_DEVICE and bool(self.access_token)
        return self._make_trakt_api_call(url, f"自定义列表 {username}/{list_id}", authenticated=use_auth)
