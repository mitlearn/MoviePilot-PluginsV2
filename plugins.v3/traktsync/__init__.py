# -*- coding: utf-8 -*-
"""
TraktSync Plugin for MoviePilot V3 (v3.1.0)

支持公开账号免 OAuth 模式与 OAuth Device Flow 模式，模块化架构，100% 纯 V3 SDK。
"""

import datetime
from pathlib import Path
from typing import Any, Dict, List, Optional, Tuple
from zoneinfo import ZoneInfo

from apscheduler.triggers.cron import CronTrigger

from app.sdk.config import settings
from app.sdk.events import Event, eventmanager
from app.sdk.logging import logger
from app.sdk.plugin import _PluginBase
from app.sdk.services import MediaServerHelper
from app.schemas.types import EventType, MessageType

from .api import TraktSyncAPI
from .client import TraktClient, _parse_iso_utc
from .models import (
    AUTH_MODE_DEVICE,
    AUTH_MODE_PUBLIC,
    DEFAULT_CRON,
    SYNC_TYPES,
    VALID_AUTH_MODES,
    build_tmdb_url,
    mask_secret_preview,
    normalize_custom_lists,
    sanitize_text,
    serialize_custom_lists,
)
from .sync_engine import TraktSyncEngine, compute_history_stats, migrate_history_identity


class TraktSync(_PluginBase):
    """Trakt 想看同步插件（MoviePilot V3）。"""

    # ── 元信息 ──
    plugin_name = "Trakt想看"
    plugin_desc = "同步Trakt想看数据，自动添加订阅。"
    plugin_icon = "Trakt_A.png"
    plugin_version = "3.1.0"
    plugin_author = "Claude"
    author_url = "https://github.com/mitlearn/MoviePilot-PluginsV2"
    plugin_config_prefix = "traktsync_"
    plugin_order = 20
    auth_level = 2

    # ── 内部服务/组件 ──
    _mediaserver_helper: Optional[MediaServerHelper] = None
    _api: Optional[TraktSyncAPI] = None
    _run_once_pending: bool = False

    # ── 配置属性 ──
    _enabled: bool = False
    _onlyonce: bool = False
    _cron: str = DEFAULT_CRON
    _notify: bool = True
    _auth_mode: str = AUTH_MODE_PUBLIC
    _trakt_username: str = ""
    _username_verified: bool = False
    _client_id: str = ""
    _client_secret: str = ""
    _refresh_token: str = ""
    _access_token: str = ""
    _token_created_at: Optional[float] = None
    _token_expires_in: Optional[int] = None
    _token_expires_at: Optional[datetime.datetime] = None
    _add_and_enable: bool = True
    _sync_type: str = "all"
    _last_sync_time: str = ""
    _custom_lists: str = ""
    _use_proxy: bool = False
    _enable_sidebar_nav: bool = False

    def init_plugin(self, config: dict = None):
        """初始化插件配置并执行历史数据幂等迁移。"""
        self.stop_service()

        if not self._mediaserver_helper:
            self._mediaserver_helper = MediaServerHelper()

        if config is not None:
            self._enabled = bool(config.get("enabled", False))
            self._cron = str(config.get("cron") or DEFAULT_CRON).strip() or DEFAULT_CRON
            self._notify = bool(config.get("notify", True))
            self._onlyonce = bool(config.get("onlyonce", False))
            auth_mode = str(config.get("auth_mode") or AUTH_MODE_PUBLIC).strip().lower()
            self._auth_mode = auth_mode if auth_mode in VALID_AUTH_MODES else AUTH_MODE_PUBLIC
            self._trakt_username = str(config.get("trakt_username") or "").strip()
            self._username_verified = bool(config.get("username_verified", self._username_verified))
            self._client_id = str(config.get("client_id") or "").strip()
            self._client_secret = str(config.get("client_secret") or "").strip()
            self._add_and_enable = bool(config.get("add_and_enable", True))
            sync_type = str(config.get("sync_type") or "all").strip().lower()
            self._sync_type = sync_type if sync_type in SYNC_TYPES else "all"
            self._custom_lists = serialize_custom_lists(config.get("custom_lists"))
            self._use_proxy = bool(config.get("use_proxy", False))
            self._enable_sidebar_nav = bool(config.get("enable_sidebar_nav", False))

            # OAuth Token：优先读取显式传入值；若前端 PUT 未携带令牌字段则从 oauth_tokens 恢复
            saved_tokens = self.get_data("oauth_tokens") or {}
            if "refresh_token" in config or "access_token" in config:
                self._refresh_token = str(config.get("refresh_token") or "").strip()
                self._access_token = str(config.get("access_token") or "").strip()
                self._token_created_at = (
                    float(config["token_created_at"])
                    if config.get("token_created_at") is not None
                    else None
                )
                self._token_expires_in = (
                    int(config["token_expires_in"])
                    if config.get("token_expires_in") is not None
                    else None
                )
                self._token_expires_at = _parse_iso_utc(config.get("token_expires_at"))
                if self._refresh_token or self._access_token:
                    self._save_oauth_data()
            elif isinstance(saved_tokens, dict) and (saved_tokens.get("refresh_token") or saved_tokens.get("access_token")):
                self._refresh_token = str(saved_tokens.get("refresh_token") or "").strip()
                self._access_token = str(saved_tokens.get("access_token") or "").strip()
                self._token_created_at = (
                    float(saved_tokens["token_created_at"])
                    if saved_tokens.get("token_created_at") is not None
                    else None
                )
                self._token_expires_in = (
                    int(saved_tokens["token_expires_in"])
                    if saved_tokens.get("token_expires_in") is not None
                    else None
                )
                self._token_expires_at = _parse_iso_utc(saved_tokens.get("token_expires_at"))

            # 上次同步时间：若未显式传入则从 sync_meta 恢复
            if config.get("last_sync_time"):
                self._last_sync_time = str(config.get("last_sync_time"))
            else:
                sync_meta = self.get_data("sync_meta") or {}
                if isinstance(sync_meta, dict) and sync_meta.get("last_sync_time"):
                    self._last_sync_time = str(sync_meta["last_sync_time"])

        # 幂等迁移旧版 tmdbid 与中文 TMDB URL
        raw_history = self.get_data("history")
        if raw_history:
            migrated, changed = migrate_history_identity(raw_history)
            if changed:
                self.save_data("history", migrated)

        if self._onlyonce:
            self._run_once_pending = True
            self._onlyonce = False
            self._persist_config()

    @property
    def api(self) -> TraktSyncAPI:
        if self._api is None:
            self._api = TraktSyncAPI(self)
        return self._api

    def get_state(self) -> bool:
        return bool(self._enabled)

    def get_render_mode(self) -> Tuple[str, Optional[str]]:
        """存在联邦构建产物时启用 Vue 渲染，否则回退 Vuetify 表单。"""
        remote_entry = Path(__file__).resolve().parent / "dist" / "assets" / "remoteEntry.js"
        if remote_entry.is_file():
            return "vue", "dist/assets"
        return "vuetify", None

    def get_sidebar_nav(self) -> List[Dict[str, Any]]:
        """仅当插件已启用且开启显示左侧导航开关时注册侧栏入口。"""
        if self.get_state() and bool(self._enable_sidebar_nav):
            return [
                {
                    "nav_key": "main",
                    "title": self.plugin_name,
                    "icon": "mdi-movie-check-outline",
                    "section": "subscribe",
                    "permission": "subscribe",
                    "order": 20,
                }
            ]
        return []

    def _save_oauth_data(self) -> None:
        self.save_data(
            "oauth_tokens",
            {
                "access_token": self._access_token,
                "refresh_token": self._refresh_token,
                "token_created_at": self._token_created_at,
                "token_expires_in": self._token_expires_in,
                "token_expires_at": self._token_expires_at.isoformat() if self._token_expires_at else None,
            },
        )

    def _persist_config(self) -> None:
        config = {
            "enabled": self._enabled,
            "notify": self._notify,
            "onlyonce": self._onlyonce,
            "cron": self._cron,
            "auth_mode": self._auth_mode,
            "trakt_username": self._trakt_username,
            "username_verified": self._username_verified,
            "client_id": self._client_id,
            "client_secret": self._client_secret,
            "refresh_token": self._refresh_token,
            "access_token": self._access_token,
            "token_created_at": self._token_created_at,
            "token_expires_in": self._token_expires_in,
            "add_and_enable": self._add_and_enable,
            "sync_type": self._sync_type,
            "last_sync_time": self._last_sync_time,
            "custom_lists": self._custom_lists,
            "use_proxy": self._use_proxy,
            "enable_sidebar_nav": self._enable_sidebar_nav,
        }
        if self._token_expires_at:
            config["token_expires_at"] = self._token_expires_at.isoformat()
        self.update_config(config)

    def _on_token_updated(self, snapshot: Dict[str, Any]) -> None:
        self._access_token = snapshot.get("access_token") or ""
        self._refresh_token = snapshot.get("refresh_token") or ""
        self._token_created_at = snapshot.get("token_created_at")
        self._token_expires_in = snapshot.get("token_expires_in")
        self._token_expires_at = _parse_iso_utc(snapshot.get("token_expires_at"))
        self._save_oauth_data()
        self._persist_config()

    def _on_token_expired_notify(self, title: str, text: str) -> None:
        if self._notify:
            self.post_message(mtype=MessageType.SiteMessage, title=title, text=text)

    def _on_sync_completed(self, last_sync_time: str) -> None:
        self._last_sync_time = last_sync_time
        self.save_data("sync_meta", {"last_sync_time": last_sync_time})
        self._persist_config()

    def get_client(self) -> TraktClient:
        return TraktClient(
            client_id=self._client_id,
            client_secret=self._client_secret,
            auth_mode=self._auth_mode,
            trakt_username=self._trakt_username,
            access_token=self._access_token,
            refresh_token=self._refresh_token,
            token_created_at=self._token_created_at,
            token_expires_in=self._token_expires_in,
            token_expires_at=self._token_expires_at,
            use_proxy=self._use_proxy,
            on_token_updated=self._on_token_updated,
            on_token_expired_notify=self._on_token_expired_notify,
        )

    def get_sync_engine(self) -> TraktSyncEngine:
        return TraktSyncEngine(
            plugin=self,
            client=self.get_client(),
            sync_type=self._sync_type,
            add_and_enable=self._add_and_enable,
            notify=self._notify,
            custom_lists=self._custom_lists,
            on_sync_completed=self._on_sync_completed,
        )

    def mark_public_verified(self, username: str, client_id: Optional[str] = None) -> None:
        if client_id:
            self._client_id = client_id.strip()
        if username:
            self._trakt_username = username.strip()
        self._auth_mode = AUTH_MODE_PUBLIC
        self._username_verified = True
        self._persist_config()

    def on_oauth_authorized(
        self,
        client_id: Optional[str] = None,
        client_secret: Optional[str] = None,
        username: Optional[str] = None,
    ) -> None:
        if client_id:
            self._client_id = client_id.strip()
        if client_secret:
            self._client_secret = client_secret.strip()
        if username:
            self._trakt_username = username.strip()
        self._auth_mode = AUTH_MODE_DEVICE
        self._persist_config()

    def disconnect_oauth(self) -> None:
        client = self.get_client()
        client.disconnect()
        self.save_data("oauth_tokens", {})
        self._persist_config()

    def build_status_payload(self) -> Dict[str, Any]:
        client = self.get_client()
        raw_history = self.get_data("history") or []
        history, changed = migrate_history_identity(raw_history)
        if changed:
            self.save_data("history", history)
        stats = compute_history_stats(history)

        remaining = client.token_remaining_seconds()
        if self._auth_mode == AUTH_MODE_PUBLIC:
            authenticated = bool(self._client_id and self._trakt_username)
            auth_status = "public_ready" if authenticated else "unconfigured"
        else:
            if not (self._client_id and self._client_secret and self._refresh_token):
                authenticated = False
                auth_status = "unconfigured"
            elif remaining is not None and remaining <= 0 and not self._refresh_token:
                authenticated = False
                auth_status = "expired"
            else:
                authenticated = True
                auth_status = "authorized"

        return {
            "enabled": bool(self._enabled),
            "auth_mode": self._auth_mode,
            "authenticated": authenticated,
            "auth_status": auth_status,
            "trakt_username": self._trakt_username,
            "username_verified": bool(self._username_verified),
            "has_client_id": bool(self._client_id),
            "has_client_secret": bool(self._client_secret),
            "has_refresh_token": bool(self._refresh_token),
            "client_id_preview": mask_secret_preview(self._client_id),
            "token_expires_at": self._token_expires_at.isoformat() if self._token_expires_at else None,
            "token_remaining_seconds": remaining,
            "last_sync_time": self._last_sync_time or "",
            "cron": self._cron or DEFAULT_CRON,
            "sync_type": self._sync_type or "all",
            "add_and_enable": bool(self._add_and_enable),
            "notify": bool(self._notify),
            "use_proxy": bool(self._use_proxy),
            "enable_sidebar_nav": bool(self._enable_sidebar_nav),
            "custom_lists": normalize_custom_lists(self._custom_lists),
            "stats": stats,
        }

    # ── 定时服务与远程控制 ──

    def _refresh_access_token_task(self) -> None:
        if self._auth_mode == AUTH_MODE_DEVICE and self._refresh_token:
            self.get_client().refresh_access_token()

    def get_service(self) -> List[Dict[str, Any]]:
        """注册 V3 定时任务（CronTrigger + ZoneInfo，含一次性 date 触发器）。"""
        services: List[Dict[str, Any]] = []
        tz = ZoneInfo(getattr(settings, "TZ", None) or "Asia/Shanghai")
        clone_id = str(getattr(self, "_plugin_id", "") or "")
        job_prefix = f"{clone_id}_" if clone_id and clone_id != self.__class__.__name__ else ""

        if self._onlyonce or self._run_once_pending:
            run_date = datetime.datetime.now(tz=tz) + datetime.timedelta(seconds=3)
            services.append(
                {
                    "id": f"{job_prefix}TraktSyncOnce",
                    "name": "Trakt想看立即同步",
                    "trigger": "date",
                    "func": self.sync,
                    "kwargs": {"run_date": run_date},
                }
            )
            self._onlyonce = False
            self._run_once_pending = False

        if self._enabled:
            if self._auth_mode == AUTH_MODE_DEVICE and self._refresh_token:
                services.append(
                    {
                        "id": f"{job_prefix}TraktTokenRefresh",
                        "name": "Trakt Token 自动刷新",
                        "trigger": "interval",
                        "func": self._refresh_access_token_task,
                        "kwargs": {"hours": 4},
                    }
                )

            cron_expr = (self._cron or DEFAULT_CRON).strip() or DEFAULT_CRON
            try:
                trigger = CronTrigger.from_crontab(cron_expr, timezone=tz)
            except Exception as err:
                logger.warning(f"Cron 表达式无效 ({cron_expr}): {sanitize_text(err)}，回退默认 {DEFAULT_CRON}")
                trigger = CronTrigger.from_crontab(DEFAULT_CRON, timezone=tz)

            services.append(
                {
                    "id": f"{job_prefix}TraktSync",
                    "name": "Trakt想看同步服务",
                    "trigger": trigger,
                    "func": self.sync,
                    "kwargs": {},
                }
            )

        return services

    def stop_service(self):
        """停止插件服务清理。"""
        self._run_once_pending = False

    @staticmethod
    def get_command() -> List[Dict[str, Any]]:
        """注册远程命令。"""
        return [
            {
                "cmd": "/trakt_sync",
                "event": EventType.PluginAction,
                "desc": "同步Trakt想看",
                "category": "订阅",
                "data": {"action": "trakt_sync"},
            }
        ]

    @eventmanager.register(EventType.PluginAction)
    def remote_sync(self, event: Event):
        """处理远程命令事件。"""
        if not event or not event.event_data:
            return
        event_data = event.event_data
        if event_data.get("action") != "trakt_sync":
            return

        logger.info("收到命令，开始执行 Trakt 想看同步...")
        self.post_message(
            channel=event_data.get("channel"),
            title="开始同步Trakt想看...",
            userid=event_data.get("user"),
        )
        self.sync()
        self.post_message(
            channel=event_data.get("channel"),
            title="同步Trakt想看数据完成！",
            userid=event_data.get("user"),
        )

    def get_actions(self) -> List[Dict[str, Any]]:
        """注册工作流动作。"""
        return [
            {
                "id": "trakt_sync",
                "name": "同步Trakt想看",
                "func": self.action_sync,
                "kwargs": {},
            },
            {
                "id": "trakt_sync_custom_lists",
                "name": "同步Trakt自定义列表",
                "func": self.action_sync_custom_lists,
                "kwargs": {},
            },
        ]

    def action_sync(self, action_content):
        try:
            self.sync()
            return True, action_content
        except Exception as err:
            logger.error(f"工作流同步失败: {sanitize_text(err)}")
            return False, action_content

    def action_sync_custom_lists(self, action_content):
        try:
            self.sync_custom_lists()
            return True, action_content
        except Exception as err:
            logger.error(f"工作流自定义列表同步失败: {sanitize_text(err)}")
            return False, action_content

    def get_api(self) -> List[Dict[str, Any]]:
        """注册 API 路由。"""
        return self.api.get_routes()

    # ── 核心同步入口（兼容直接调用与定时任务） ──

    def sync(self) -> Dict[str, Any]:
        """执行全量同步（Watchlist + 自定义列表）。"""
        return self.get_sync_engine().sync(scope="all")

    def sync_custom_lists(self) -> Dict[str, Any]:
        """仅同步自定义列表。"""
        return self.get_sync_engine().sync(scope="custom_lists")

    def delete_history(
        self,
        media_source: Optional[str] = None,
        media_id: Optional[str] = None,
        tmdbid: Optional[str] = None,
        season: Optional[int] = None,
        delete_subscribe: bool = False,
    ) -> Dict[str, Any]:
        """精确删除历史记录（及可选对应订阅）。"""
        return self.get_sync_engine().delete_history(
            media_source=media_source,
            media_id=media_id,
            tmdbid=tmdbid,
            season=season,
            delete_subscribe=delete_subscribe,
        )

    # ── Vuetify 回退 UI（当无 dist/assets/remoteEntry.js 时使用） ──

    def get_form(self) -> Tuple[List[dict], Dict[str, Any]]:
        """Vuetify 回退配置表单（不含敏感回调或系统令牌）。"""
        return [
            {
                "component": "VForm",
                "content": [
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 3},
                                "content": [{"component": "VSwitch", "props": {"model": "enabled", "label": "启用插件"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 3},
                                "content": [{"component": "VSwitch", "props": {"model": "notify", "label": "发送通知"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 3},
                                "content": [{"component": "VSwitch", "props": {"model": "onlyonce", "label": "立即运行一次"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 3},
                                "content": [{"component": "VSwitch", "props": {"model": "enable_sidebar_nav", "label": "显示到左侧导航"}}],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 4},
                                "content": [{
                                    "component": "VSelect",
                                    "props": {
                                        "model": "auth_mode",
                                        "label": "认证模式",
                                        "items": [
                                            {"title": "公开账号模式（免 OAuth，免费推荐）", "value": "public"},
                                            {"title": "OAuth 授权模式（Device Flow）", "value": "device"},
                                        ],
                                    },
                                }],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 4},
                                "content": [{"component": "VTextField", "props": {"model": "client_id", "label": "Client ID"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 4},
                                "content": [{"component": "VTextField", "props": {"model": "trakt_username", "label": "Trakt 用户名（公开模式）"}}],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [{"component": "VCronField", "props": {"model": "cron", "label": "同步周期", "placeholder": "0 8 * * *"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [{
                                    "component": "VSelect",
                                    "props": {
                                        "model": "sync_type",
                                        "label": "Watchlist 同步类型",
                                        "items": [
                                            {"title": "全部", "value": "all"},
                                            {"title": "仅电影", "value": "movie"},
                                            {"title": "仅剧集（整剧+单季）", "value": "tv"},
                                            {"title": "仅整剧", "value": "show"},
                                            {"title": "仅单季", "value": "season"},
                                        ],
                                    },
                                }],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [{"component": "VSwitch", "props": {"model": "add_and_enable", "label": "新增订阅默认激活"}}],
                            },
                            {
                                "component": "VCol",
                                "props": {"cols": 12, "md": 6},
                                "content": [{"component": "VSwitch", "props": {"model": "use_proxy", "label": "使用系统代理"}}],
                            },
                        ],
                    },
                    {
                        "component": "VRow",
                        "content": [
                            {
                                "component": "VCol",
                                "props": {"cols": 12},
                                "content": [{
                                    "component": "VTextField",
                                    "props": {
                                        "model": "custom_lists",
                                        "label": "自定义列表",
                                        "placeholder": "username/list_id 或完整 Trakt 列表 URL，多个用逗号分隔",
                                    },
                                }],
                            },
                        ],
                    },
                ],
            }
        ], {
            "enabled": False,
            "notify": True,
            "onlyonce": False,
            "enable_sidebar_nav": False,
            "auth_mode": AUTH_MODE_PUBLIC,
            "trakt_username": "",
            "client_id": "",
            "client_secret": "",
            "cron": DEFAULT_CRON,
            "sync_type": "all",
            "add_and_enable": True,
            "use_proxy": False,
            "custom_lists": "",
        }

    def get_page(self) -> Optional[List[dict]]:
        """Vuetify 回退详情页（已修复 TMDB URL 为 movie/tv，且不暴露系统令牌）。"""
        raw = self.get_data("history") or []
        historys, changed = migrate_history_identity(raw)
        if changed:
            self.save_data("history", historys)

        stats = compute_history_stats(historys)
        last_sync_time = self._last_sync_time or "未同步"

        header = {
            "component": "VRow",
            "props": {"class": "mb-3"},
            "content": [
                {
                    "component": "VCol",
                    "props": {"cols": 12, "md": 3, "sm": 6},
                    "content": [{
                        "component": "VCard",
                        "props": {"variant": "tonal"},
                        "content": [{
                            "component": "VCardText",
                            "text": f"上次同步：{last_sync_time}",
                        }],
                    }],
                },
                {
                    "component": "VCol",
                    "props": {"cols": 12, "md": 3, "sm": 6},
                    "content": [{
                        "component": "VCard",
                        "props": {"variant": "tonal"},
                        "content": [{
                            "component": "VCardText",
                            "text": f"累计记录：{stats['total']}",
                        }],
                    }],
                },
                {
                    "component": "VCol",
                    "props": {"cols": 12, "md": 3, "sm": 6},
                    "content": [{
                        "component": "VCard",
                        "props": {"variant": "tonal"},
                        "content": [{
                            "component": "VCardText",
                            "text": f"电影 {stats['movies']} / 整剧 {stats['shows']} / 单季 {stats['seasons']}",
                        }],
                    }],
                },
            ],
        }

        if not historys:
            return [header, {"component": "div", "text": "暂无同步记录", "props": {"class": "text-center mt-5"}}]

        historys = sorted(historys, key=lambda x: x.get("time") or "", reverse=True)
        cards = []
        for item in historys:
            tmdb_url = item.get("tmdb_url") or build_tmdb_url(
                item.get("media_source") or "tmdb",
                item.get("media_id") or item.get("tmdbid"),
                item.get("type"),
            )
            title_node = (
                {
                    "component": "a",
                    "props": {"href": tmdb_url, "target": "_blank"},
                    "text": item.get("title") or "",
                }
                if tmdb_url
                else {"component": "span", "text": item.get("title") or ""}
            )
            cards.append({
                "component": "VCard",
                "content": [
                    {"component": "VCardTitle", "content": [title_node]},
                    {"component": "VCardText", "text": f"来源：{item.get('source', 'watchlist')} · 时间：{item.get('time', '')}"},
                ],
            })

        return [header, {"component": "div", "props": {"class": "grid gap-3 grid-info-card"}, "content": cards}]
