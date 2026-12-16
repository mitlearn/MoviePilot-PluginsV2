import datetime
import hmac
import html
import threading
import time
from urllib.parse import quote, urlparse
import pytz
from typing import Optional, List, Dict, Tuple, Any
from apscheduler.schedulers.background import BackgroundScheduler
from apscheduler.triggers.cron import CronTrigger

from app.core.config import settings
from app.core.event import eventmanager, Event
from app.log import logger
from app.plugins import _PluginBase
from app.schemas.types import EventType, NotificationType, MediaType, SystemConfigKey
from app.utils.http import RequestUtils
from app.chain.subscribe import SubscribeChain
from app.chain.download import DownloadChain
from app.chain.search import SearchChain
from app.helper.mediaserver import MediaServerHelper
from app.core.metainfo import MetaInfo
from app.db.systemconfig_oper import SystemConfigOper
from app.db.subscribe_oper import SubscribeOper


class TraktSync(_PluginBase):
    # ── 元信息（类变量）──
    plugin_name = "Trakt想看"
    plugin_desc = "同步Trakt想看数据，自动添加订阅。"
    plugin_icon = "Trakt_A.png"
    plugin_version = "0.6.0"
    plugin_author = "Claude"
    author_url = "https://github.com/mitlearn/MoviePilot-PluginsV2"
    plugin_config_prefix = "traktsync_"
    plugin_order = 20
    auth_level = 2

    # ── Trakt API 配置 ──
    _api_base = "https://api.trakt.tv"
    _oauth_url = f"{_api_base}/oauth/token"
    _device_code_url = f"{_api_base}/oauth/device/code"
    _device_token_url = f"{_api_base}/oauth/device/token"
    _watchlist_movies_url = f"{_api_base}/sync/watchlist/movies"
    _watchlist_shows_url = f"{_api_base}/sync/watchlist/shows"
    _watchlist_seasons_url = f"{_api_base}/sync/watchlist/seasons"
    _api_version = "2"

    # ── 私有属性 ──
    _scheduler: Optional[BackgroundScheduler] = None
    _mediaserver_helper: Optional[MediaServerHelper] = None
    _device_poll_stop: Optional[threading.Event] = None
    _device_poll_thread: Optional[threading.Thread] = None

    # ── 配置属性 ──
    _enabled: bool = False
    _onlyonce: bool = False
    _cron: str = ""
    _notify: bool = True
    _auth_mode: str = "public"  # 认证模式：public（公开用户名模式）/ device（OAuth Device Flow）
    _trakt_username: str = ""
    _client_id: str = ""
    _client_secret: str = ""
    _start_device_auth: bool = False
    _refresh_token: str = ""
    _access_token: str = ""
    _token_created_at: Optional[int] = None
    _token_expires_in: Optional[int] = None
    _token_expires_at: Optional[datetime.datetime] = None
    _device_code: str = ""
    _user_code: str = ""
    _verification_url: str = ""
    _device_expires_at: Optional[float] = None
    _device_interval: int = 5
    _add_and_enable: bool = True  # 添加并启用订阅（开启则state=N，关闭则state=S）
    _sync_type: str = "all"  # 同步类型：all/movie/tv
    _last_sync_time: str = ""  # 上次同步时间
    _tabs: str = "sync_tab"  # 当前标签页
    _custom_lists: str = ""  # 自定义列表（格式：username/list_id，多个用逗号分隔）
    _use_proxy: bool = False  # 使用系统代理访问Trakt API

    def init_plugin(self, config: dict = None):
        """初始化插件配置"""
        # 停止旧的调度任务与设备轮询线程
        self.stop_service()

        # 初始化 MediaServer Helper
        if not self._mediaserver_helper:
            self._mediaserver_helper = MediaServerHelper()

        # 读取配置
        if config:
            self._enabled = config.get("enabled", False)
            self._cron = config.get("cron", "")
            self._notify = config.get("notify", True)
            self._onlyonce = config.get("onlyonce", False)
            self._trakt_username = str(config.get("trakt_username") or "").strip()
            self._client_id = str(config.get("client_id") or "").strip()
            self._client_secret = str(config.get("client_secret") or "").strip()
            self._refresh_token = str(config.get("refresh_token") or "").strip()
            self._access_token = str(config.get("access_token") or "").strip()
            self._start_device_auth = bool(config.get("start_device_auth", False))
            self._add_and_enable = config.get("add_and_enable", True)
            self._sync_type = config.get("sync_type", "all")
            self._last_sync_time = config.get("last_sync_time", "")
            self._tabs = config.get("_tabs", "sync_tab")
            self._custom_lists = config.get("custom_lists", "")
            self._use_proxy = config.get("use_proxy", False)

            raw_auth_mode = str(config.get("auth_mode") or "").strip().lower()
            if raw_auth_mode in ("public", "device"):
                self._auth_mode = raw_auth_mode
            elif self._refresh_token:
                # 兼容旧版已保存 OAuth Refresh Token 的配置
                self._auth_mode = "device"
            else:
                self._auth_mode = "public"

            # 解析 token 时间信息
            raw_created_at = config.get("token_created_at")
            try:
                self._token_created_at = int(raw_created_at) if raw_created_at is not None else None
            except (TypeError, ValueError):
                self._token_created_at = None

            raw_expires_in = config.get("token_expires_in")
            try:
                self._token_expires_in = int(raw_expires_in) if raw_expires_in is not None else None
            except (TypeError, ValueError):
                self._token_expires_in = None

            token_expires_str = config.get("token_expires_at")
            if token_expires_str:
                try:
                    dt = datetime.datetime.fromisoformat(token_expires_str)
                    if dt.tzinfo is None:
                        dt = dt.replace(tzinfo=pytz.UTC)
                    self._token_expires_at = dt
                except Exception as e:
                    logger.error(f"解析 token 过期时间失败: {str(e)}")
                    self._token_expires_at = None
            else:
                self._token_expires_at = None

            # 恢复设备码状态（如果仍在有效期内）
            raw_dev_exp = config.get("device_expires_at")
            try:
                dev_exp = float(raw_dev_exp) if raw_dev_exp is not None else None
            except (TypeError, ValueError):
                dev_exp = None
            if dev_exp and time.time() < dev_exp and config.get("device_code"):
                self._device_code = str(config.get("device_code") or "")
                self._user_code = str(config.get("user_code") or "")
                self._verification_url = str(config.get("verification_url") or "")
                self._device_expires_at = dev_exp
                try:
                    self._device_interval = max(1, int(config.get("device_interval") or 5))
                except (TypeError, ValueError):
                    self._device_interval = 5
            else:
                self.__clear_device_flow_state()

            # 设备授权模式：仅当明确开启发起授权，或刚配置好凭证且无 Token 时启动 Device Flow
            if self._auth_mode == "device" and self._client_id and self._client_secret:
                if self._start_device_auth or (not self._refresh_token and not self._device_code and self._enabled):
                    self._start_device_auth = False
                    if self.__start_device_flow_async():
                        self.__update_config()
                elif self._start_device_auth:
                    self._start_device_auth = False
                    self.__update_config()
            elif self._start_device_auth:
                self._start_device_auth = False
                self.__update_config()

        # 立即运行一次
        if self._enabled or self._onlyonce:
            if self._onlyonce:
                logger.info("Trakt想看服务启动，立即运行一次")
                self._scheduler = BackgroundScheduler(timezone=settings.TZ)
                self._scheduler.add_job(
                    func=self.sync,
                    trigger='date',
                    run_date=datetime.datetime.now(tz=pytz.timezone(settings.TZ))
                             + datetime.timedelta(seconds=3)
                )
                if self._scheduler.get_jobs():
                    self._scheduler.print_jobs()
                    self._scheduler.start()

            # 一次性开关用完即关
            if self._onlyonce:
                self._onlyonce = False
                self.__update_config()

    def get_state(self) -> bool:
        """获取插件状态"""
        return self._enabled

    def __update_config(self):
        """持久化配置"""
        config = {
            "enabled": self._enabled,
            "notify": self._notify,
            "onlyonce": self._onlyonce,
            "cron": self._cron,
            "auth_mode": self._auth_mode,
            "trakt_username": self._trakt_username,
            "client_id": self._client_id,
            "client_secret": self._client_secret,
            "start_device_auth": self._start_device_auth,
            "refresh_token": self._refresh_token,
            "access_token": self._access_token,
            "add_and_enable": self._add_and_enable,
            "sync_type": self._sync_type,
            "last_sync_time": self._last_sync_time,
            "_tabs": self._tabs,
            "custom_lists": self._custom_lists,
            "use_proxy": self._use_proxy,
        }
        if self._token_created_at is not None:
            config["token_created_at"] = self._token_created_at
        if self._token_expires_in is not None:
            config["token_expires_in"] = self._token_expires_in
        if self._token_expires_at:
            config["token_expires_at"] = self._token_expires_at.isoformat()
        if self._device_code and self._device_expires_at:
            config["device_code"] = self._device_code
            config["user_code"] = self._user_code
            config["verification_url"] = self._verification_url
            config["device_expires_at"] = self._device_expires_at
            config["device_interval"] = self._device_interval
        self.update_config(config)

    def get_form(self) -> Tuple[List[dict], Dict[str, Any]]:
        """返回配置页面"""
        return [
            {
                'component': 'VForm',
                'content': [
                    {
                        'component': 'VRow',
                        'content': [
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 4},
                                'content': [{
                                    'component': 'VSwitch',
                                    'props': {
                                        'model': 'enabled',
                                        'label': '启用插件'
                                    }
                                }]
                            },
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 4},
                                'content': [{
                                    'component': 'VSwitch',
                                    'props': {
                                        'model': 'notify',
                                        'label': '发送通知'
                                    }
                                }]
                            },
                            {
                                'component': 'VCol',
                                'props': {'cols': 12, 'md': 4},
                                'content': [{
                                    'component': 'VSwitch',
                                    'props': {
                                        'model': 'onlyonce',
                                        'label': '立即运行一次'
                                    }
                                }]
                            },
                        ]
                    },
                    {
                        'component': 'VTabs',
                        'props': {
                            'model': '_tabs',
                            'style': {
                                'margin-top': '8px',
                                'margin-bottom': '16px'
                            },
                            'stacked': True,
                            'fixed-tabs': True
                        },
                        'content': [
                            {
                                'component': 'VTab',
                                'props': {
                                    'value': 'sync_tab'
                                },
                                'text': '同步设置'
                            },
                            {
                                'component': 'VTab',
                                'props': {
                                    'value': 'trakt_tab'
                                },
                                'text': 'Trakt配置'
                            }
                        ]
                    },
                    {
                        'component': 'VWindow',
                        'props': {
                            'model': '_tabs'
                        },
                        'content': [
                            # 标签页1：同步设置
                            {
                                'component': 'VWindowItem',
                                'props': {
                                    'value': 'sync_tab'
                                },
                                'content': [
                                    {
                                        'component': 'VRow',
                                        'props': {
                                            'style': {
                                                'margin-top': '0px'
                                            }
                                        },
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 6},
                                                'content': [{
                                                    'component': 'VCronField',
                                                    'props': {
                                                        'model': 'cron',
                                                        'label': '同步周期',
                                                        'placeholder': '如：0 8 * * *',
                                                        'hint': '5位cron表达式，留空则默认每天执行一次',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 6},
                                                'content': [{
                                                    'component': 'VSelect',
                                                    'props': {
                                                        'model': 'sync_type',
                                                        'label': 'Watchlist同步类型',
                                                        'items': [
                                                            {'title': '全部', 'value': 'all'},
                                                            {'title': '仅电影', 'value': 'movie'},
                                                            {'title': '仅剧集', 'value': 'tv'},
                                                            {'title': '仅整剧', 'value': 'show'},
                                                            {'title': '仅单季', 'value': 'season'}
                                                        ],
                                                        'hint': '仅对Watchlist生效，自定义列表全同步。仅剧集=整剧+单季，仅整剧=完整剧集，仅单季=单独季度',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12},
                                                'content': [{
                                                    'component': 'VSwitch',
                                                    'props': {
                                                        'model': 'add_and_enable',
                                                        'label': '添加启用的订阅',
                                                        'hint': '开启后添加的订阅为激活状态(N)，MoviePilot会自动搜索下载；关闭后为暂停状态(S)，不会触发搜索',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12},
                                                'content': [{
                                                    'component': 'VTextField',
                                                    'props': {
                                                        'model': 'custom_lists',
                                                        'label': '自定义列表',
                                                        'placeholder': '如：username/list_id 或 https://trakt.tv/users/username/lists/list_id',
                                                        'hint': '支持Trakt自定义列表URL或username/list_id格式，多个用逗号分隔',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            }
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12},
                                                'content': [{
                                                    'component': 'VAlert',
                                                    'props': {
                                                        'type': 'info',
                                                        'variant': 'tonal',
                                                        'text': '同步设置说明：\n'
                                                               '• 同步周期：设置定时同步的执行周期，支持cron表达式\n'
                                                               '• Watchlist同步类型：选择同步电影、剧集或全部（仅对Watchlist生效）\n'
                                                               '• 添加启用的订阅：开启后添加的订阅为激活状态(N)会触发搜索，关闭后为暂停状态(S)\n'
                                                               '• 自定义列表：全同步电影和剧集，不受Watchlist同步类型限制，支持多个列表（逗号分隔）'
                                                    }
                                                }]
                                            }
                                        ]
                                    }
                                ]
                            },
                            # 标签页2：Trakt配置
                            {
                                'component': 'VWindowItem',
                                'props': {
                                    'value': 'trakt_tab'
                                },
                                'content': [
                                    {
                                        'component': 'VRow',
                                        'props': {
                                            'style': {
                                                'margin-top': '0px'
                                            }
                                        },
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 4},
                                                'content': [{
                                                    'component': 'VSelect',
                                                    'props': {
                                                        'model': 'auth_mode',
                                                        'label': '认证模式',
                                                        'items': [
                                                            {'title': '公开列表模式（默认，Client ID + 用户名）', 'value': 'public'},
                                                            {'title': '设备授权模式（OAuth Device Flow）', 'value': 'device'}
                                                        ],
                                                        'hint': '公开模式无需登录授权即可同步公开账号 Watchlist；私密账号请选择设备授权模式',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 4},
                                                'content': [{
                                                    'component': 'VTextField',
                                                    'props': {
                                                        'model': 'trakt_username',
                                                        'label': 'Trakt 用户名',
                                                        'placeholder': '如：your_trakt_username',
                                                        'hint': '公开模式必填，对应 trakt.tv/users/{username}',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 4},
                                                'content': [{
                                                    'component': 'VSwitch',
                                                    'props': {
                                                        'model': 'use_proxy',
                                                        'label': '使用代理',
                                                        'hint': '开启后使用系统代理访问Trakt API',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            }
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 6},
                                                'content': [{
                                                    'component': 'VTextField',
                                                    'props': {
                                                        'model': 'client_id',
                                                        'label': 'Client ID',
                                                        'placeholder': '请输入Trakt应用的Client ID'
                                                    }
                                                }]
                                            },
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 6},
                                                'content': [{
                                                    'component': 'VTextField',
                                                    'props': {
                                                        'model': 'client_secret',
                                                        'label': 'Client Secret（设备授权模式必填）',
                                                        'placeholder': '公开模式可留空',
                                                        'type': 'password'
                                                    }
                                                }]
                                            },
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 4},
                                                'content': [{
                                                    'component': 'VSwitch',
                                                    'props': {
                                                        'model': 'start_device_auth',
                                                        'label': '发起设备授权',
                                                        'hint': '设备模式下开启并保存后，将生成激活码并在通知与详情页展示',
                                                        'persistent-hint': True
                                                    }
                                                }]
                                            },
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12, 'md': 8},
                                                'content': [{
                                                    'component': 'VTextField',
                                                    'props': {
                                                        'model': 'refresh_token',
                                                        'label': 'Refresh Token（设备模式自动获取，可选）',
                                                        'placeholder': '通过设备授权自动保存',
                                                        'hint': '完成设备授权后自动写入；Token 有效期约 24 小时，过期前将自动动态刷新',
                                                        'persistent-hint': True,
                                                        'type': 'password'
                                                    }
                                                }]
                                            },
                                        ]
                                    },
                                    {
                                        'component': 'VRow',
                                        'content': [
                                            {
                                                'component': 'VCol',
                                                'props': {'cols': 12},
                                                'content': [{
                                                    'component': 'VAlert',
                                                    'props': {
                                                        'type': 'info',
                                                        'variant': 'tonal',
                                                        'text': 'Trakt配置说明（双模式）：\n'
                                                               '1. 前往 https://trakt.tv/oauth/applications/new 创建应用获取 Client ID（Redirect URI 可填任意占位如 http://localhost）\n'
                                                               '2. 【公开模式（默认，推荐）】选择公开模式，仅需填写 Client ID 与 Trakt 用户名（需在 Trakt 隐私设置中保持个人资料公开），保存后可调用 /verify_public 验证\n'
                                                               '3. 【设备授权模式（私密列表）】选择设备模式，填写 Client ID 和 Client Secret，开启「发起设备授权」并保存（或使用 /trakt_auth 命令）\n'
                                                               '4. 按日志/通知/详情页提示访问 https://trakt.tv/activate 并输入设备激活码，插件会自动轮询获取 Token\n'
                                                               '5. Trakt OAuth Token 有效期约 24 小时，插件会基于 created_at + expires_in 在剩余时间不足阈值时自动刷新'
                                                    }
                                                }]
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    }
                ]
            }
        ], {
            "enabled": False,
            "notify": True,
            "onlyonce": False,
            "cron": "0 8 * * *",
            "sync_type": "all",
            "add_and_enable": True,
            "use_proxy": False,
            "auth_mode": "public",
            "trakt_username": "",
            "client_id": "",
            "client_secret": "",
            "start_device_auth": False,
            "refresh_token": "",
            "custom_lists": "",
            "_tabs": "sync_tab"
        }

    def get_page(self) -> Optional[List[dict]]:
        """插件详情页面"""
        from app.utils.string import StringUtils

        # 查询同步详情
        historys = self.get_data('history') or []

        # 统计数据
        total_count = len(historys)
        movies_count = len([h for h in historys if h.get("type") == "电影"])
        tv_count = len([h for h in historys if h.get("type") == "电视剧"])

        # 获取上次同步时间
        last_sync_time = self._last_sync_time or "未同步"

        # Header 统计信息（参考 BrushFlow 样式）
        header_elements = [
            {
                'component': 'VRow',
                'props': {
                    'class': 'mb-3'
                },
                'content': [
                    # 上次同步时间
                    {
                        'component': 'VCol',
                        'props': {
                            'cols': 12,
                            'md': 3,
                            'sm': 6
                        },
                        'content': [
                            {
                                'component': 'VCard',
                                'props': {
                                    'variant': 'tonal',
                                },
                                'content': [
                                    {
                                        'component': 'VCardText',
                                        'props': {
                                            'class': 'd-flex align-center',
                                        },
                                        'content': [
                                            {
                                                'component': 'VAvatar',
                                                'props': {
                                                    'rounded': True,
                                                    'variant': 'text',
                                                    'class': 'me-3'
                                                },
                                                'content': [
                                                    {
                                                        'component': 'VIcon',
                                                        'props': {
                                                            'icon': 'mdi-clock-outline',
                                                            'size': '28'
                                                        }
                                                    }
                                                ]
                                            },
                                            {
                                                'component': 'div',
                                                'content': [
                                                    {
                                                        'component': 'span',
                                                        'props': {
                                                            'class': 'text-caption'
                                                        },
                                                        'text': '上次同步'
                                                    },
                                                    {
                                                        'component': 'div',
                                                        'props': {
                                                            'class': 'd-flex align-center flex-wrap'
                                                        },
                                                        'content': [
                                                            {
                                                                'component': 'span',
                                                                'props': {
                                                                    'class': 'text-h6'
                                                                },
                                                                'text': last_sync_time
                                                            }
                                                        ]
                                                    }
                                                ]
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    },
                    # 同步总数
                    {
                        'component': 'VCol',
                        'props': {
                            'cols': 12,
                            'md': 3,
                            'sm': 6
                        },
                        'content': [
                            {
                                'component': 'VCard',
                                'props': {
                                    'variant': 'tonal',
                                },
                                'content': [
                                    {
                                        'component': 'VCardText',
                                        'props': {
                                            'class': 'd-flex align-center',
                                        },
                                        'content': [
                                            {
                                                'component': 'VAvatar',
                                                'props': {
                                                    'rounded': True,
                                                    'variant': 'text',
                                                    'class': 'me-3'
                                                },
                                                'content': [
                                                    {
                                                        'component': 'VIcon',
                                                        'props': {
                                                            'icon': 'mdi-format-list-bulleted',
                                                            'size': '28'
                                                        }
                                                    }
                                                ]
                                            },
                                            {
                                                'component': 'div',
                                                'content': [
                                                    {
                                                        'component': 'span',
                                                        'props': {
                                                            'class': 'text-caption'
                                                        },
                                                        'text': '同步总数'
                                                    },
                                                    {
                                                        'component': 'div',
                                                        'props': {
                                                            'class': 'd-flex align-center flex-wrap'
                                                        },
                                                        'content': [
                                                            {
                                                                'component': 'span',
                                                                'props': {
                                                                    'class': 'text-h6'
                                                                },
                                                                'text': str(total_count)
                                                            }
                                                        ]
                                                    }
                                                ]
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    },
                    # 电影数量
                    {
                        'component': 'VCol',
                        'props': {
                            'cols': 12,
                            'md': 3,
                            'sm': 6
                        },
                        'content': [
                            {
                                'component': 'VCard',
                                'props': {
                                    'variant': 'tonal',
                                },
                                'content': [
                                    {
                                        'component': 'VCardText',
                                        'props': {
                                            'class': 'd-flex align-center',
                                        },
                                        'content': [
                                            {
                                                'component': 'VAvatar',
                                                'props': {
                                                    'rounded': True,
                                                    'variant': 'text',
                                                    'class': 'me-3'
                                                },
                                                'content': [
                                                    {
                                                        'component': 'VIcon',
                                                        'props': {
                                                            'icon': 'mdi-movie-outline',
                                                            'size': '28'
                                                        }
                                                    }
                                                ]
                                            },
                                            {
                                                'component': 'div',
                                                'content': [
                                                    {
                                                        'component': 'span',
                                                        'props': {
                                                            'class': 'text-caption'
                                                        },
                                                        'text': '电影数量'
                                                    },
                                                    {
                                                        'component': 'div',
                                                        'props': {
                                                            'class': 'd-flex align-center flex-wrap'
                                                        },
                                                        'content': [
                                                            {
                                                                'component': 'span',
                                                                'props': {
                                                                    'class': 'text-h6'
                                                                },
                                                                'text': str(movies_count)
                                                            }
                                                        ]
                                                    }
                                                ]
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    },
                    # 剧集数量
                    {
                        'component': 'VCol',
                        'props': {
                            'cols': 12,
                            'md': 3,
                            'sm': 6
                        },
                        'content': [
                            {
                                'component': 'VCard',
                                'props': {
                                    'variant': 'tonal',
                                },
                                'content': [
                                    {
                                        'component': 'VCardText',
                                        'props': {
                                            'class': 'd-flex align-center',
                                        },
                                        'content': [
                                            {
                                                'component': 'VAvatar',
                                                'props': {
                                                    'rounded': True,
                                                    'variant': 'text',
                                                    'class': 'me-3'
                                                },
                                                'content': [
                                                    {
                                                        'component': 'VIcon',
                                                        'props': {
                                                            'icon': 'mdi-television-classic',
                                                            'size': '28'
                                                        }
                                                    }
                                                ]
                                            },
                                            {
                                                'component': 'div',
                                                'content': [
                                                    {
                                                        'component': 'span',
                                                        'props': {
                                                            'class': 'text-caption'
                                                        },
                                                        'text': '剧集数量'
                                                    },
                                                    {
                                                        'component': 'div',
                                                        'props': {
                                                            'class': 'd-flex align-center flex-wrap'
                                                        },
                                                        'content': [
                                                            {
                                                                'component': 'span',
                                                                'props': {
                                                                    'class': 'text-h6'
                                                                },
                                                                'text': str(tv_count)
                                                            }
                                                        ]
                                                    }
                                                ]
                                            }
                                        ]
                                    }
                                ]
                            }
                        ]
                    }
                ]
            }
        ]

        # 如果有等待激活的设备授权码，在顶部展示激活指引
        if (
            self._auth_mode == "device"
            and self._user_code
            and self._verification_url
            and (not self._device_expires_at or time.time() < self._device_expires_at)
        ):
            parsed_verify = urlparse(self._verification_url)
            safe_verify_url = self._verification_url if parsed_verify.scheme == "https" else "https://trakt.tv/activate"
            header_elements.insert(0, {
                'component': 'VRow',
                'props': {'class': 'mb-3'},
                'content': [{
                    'component': 'VCol',
                    'props': {'cols': 12},
                    'content': [{
                        'component': 'VAlert',
                        'props': {
                            'type': 'warning',
                            'variant': 'tonal',
                            'title': '等待完成 Trakt 设备授权',
                            'text': f'请在浏览器打开 {safe_verify_url} 并输入激活码：{self._user_code}'
                        }
                    }]
                }]
            })

        # 如果没有历史记录
        if not historys:
            return header_elements + [
                {
                    'component': 'div',
                    'text': '暂无同步记录',
                    'props': {
                        'class': 'text-center mt-5',
                    }
                }
            ]

        # 数据按时间降序排序
        historys = sorted(historys, key=lambda x: x.get('time'), reverse=True)

        # 拼装页面
        contents = []
        for history in historys:
            title = history.get("title")
            poster = history.get("poster")
            mtype = history.get("type")
            season = history.get("season")
            source = history.get("source", "watchlist")
            time_str = history.get("time")
            tmdbid = history.get("tmdbid")
            tmdb_type = self._get_tmdb_type(mtype)
            action = "下载" if history.get("action") == "download" else "订阅" if history.get("action") == "subscribe" \
                else "添加" if history.get("action") == "add" else "存在" if history.get("action") == "exist" else history.get("action")

            # 根据source显示类型：watchlist显示媒体类型，自定义列表显示列表名称
            if source == "watchlist":
                display_type = mtype
            else:
                display_type = source

            delete_params: Dict[str, Any] = {'tmdbid': tmdbid}
            if mtype:
                delete_params['mtype'] = mtype
            if season is not None:
                delete_params['season'] = season

            contents.append(
                {
                    'component': 'VCard',
                    'content': [
                        {
                            "component": "VDialogCloseBtn",
                            "props": {
                                'innerClass': 'absolute top-0 right-0',
                            },
                            'events': {
                                'click': {
                                    'api': 'plugin/TraktSync/delete_history',
                                    'method': 'get',
                                    'params': delete_params
                                }
                            },
                        },
                        {
                            'component': 'div',
                            'props': {
                                'class': 'd-flex justify-space-start flex-nowrap flex-row',
                            },
                            'content': [
                                {
                                    'component': 'div',
                                    'content': [
                                        {
                                            'component': 'VImg',
                                            'props': {
                                                'src': poster,
                                                'height': 120,
                                                'width': 80,
                                                'aspect-ratio': '2/3',
                                                'class': 'object-cover shadow ring-gray-500',
                                                'cover': True
                                            }
                                        }
                                    ]
                                },
                                {
                                    'component': 'div',
                                    'content': [
                                        {
                                            'component': 'VCardTitle',
                                            'props': {
                                                'class': 'ps-1 pe-5 break-words whitespace-break-spaces'
                                            },
                                            'content': [
                                                {
                                                    'component': 'a',
                                                    'props': {
                                                        'href': f"https://www.themoviedb.org/{tmdb_type}/{tmdbid}",
                                                        'target': '_blank'
                                                    },
                                                    'text': title
                                                }
                                            ]
                                        },
                                        {
                                            'component': 'VCardText',
                                            'props': {
                                                'class': 'pa-0 px-2'
                                            },
                                            'text': f'类型：{display_type}'
                                        },
                                        {
                                            'component': 'VCardText',
                                            'props': {
                                                'class': 'pa-0 px-2'
                                            },
                                            'text': f'时间：{time_str}'
                                        },
                                        {
                                            'component': 'VCardText',
                                            'props': {
                                                'class': 'pa-0 px-2'
                                            },
                                            'text': f'操作：{action}'
                                        }
                                    ]
                                }
                            ]
                        }
                    ]
                }
            )

        return header_elements + [
            {
                'component': 'div',
                'props': {
                    'class': 'grid gap-3 grid-info-card',
                },
                'content': contents
            }
        ]

    def get_service(self) -> List[Dict[str, Any]]:
        """注册常驻定时服务"""
        services = []

        # Token 自动刷新服务（仅设备授权模式启用，每小时检查一次动态阈值）
        if self._enabled and self._auth_mode == "device" and self._refresh_token:
            services.append({
                "id": "TraktTokenRefresh",
                "name": "Trakt Token自动刷新",
                "trigger": "interval",
                "func": self.__refresh_access_token,
                "kwargs": {"hours": 1}
            })

        # 同步服务
        if self._enabled and self._cron:
            services.append({
                "id": "TraktSync",
                "name": "Trakt想看同步服务",
                "trigger": CronTrigger.from_crontab(self._cron),
                "func": self.sync,
                "kwargs": {}
            })
        elif self._enabled:
            # 无 cron 时，默认每天执行一次
            services.append({
                "id": "TraktSync",
                "name": "Trakt想看同步服务",
                "trigger": "interval",
                "func": self.sync,
                "kwargs": {"days": 1}
            })

        return services

    @staticmethod
    def get_command() -> List[Dict[str, Any]]:
        """注册远程命令"""
        return [
            {
                "cmd": "/trakt_sync",
                "event": EventType.PluginAction,
                "desc": "同步Trakt想看",
                "category": "订阅",
                "data": {
                    "action": "trakt_sync"
                }
            },
            {
                "cmd": "/trakt_auth",
                "event": EventType.PluginAction,
                "desc": "发起Trakt设备授权",
                "category": "订阅",
                "data": {
                    "action": "trakt_auth"
                }
            }
        ]

    @eventmanager.register(EventType.PluginAction)
    def remote_sync(self, event: Event):
        """远程命令事件处理"""
        if event:
            event_data = event.event_data
            if not event_data:
                return

            action = event_data.get("action")
            if action not in ["trakt_sync", "trakt_auth"]:
                return

            # 发起设备授权
            if action == "trakt_auth":
                channel = event_data.get("channel")
                user = event_data.get("user")
                if self._auth_mode != "device":
                    self.post_message(
                        channel=channel,
                        title="Trakt当前为公开模式",
                        text="公开模式无需 OAuth 设备授权，仅需配置 Client ID 与 Trakt 用户名；如需授权请先切换为设备授权模式。",
                        userid=user
                    )
                    return

                if not self._client_id or not self._client_secret:
                    self.post_message(
                        channel=channel,
                        title="发起设备授权失败",
                        text="请先在插件配置中填写 Client ID 和 Client Secret",
                        userid=user
                    )
                    return

                if self.__start_device_flow_async():
                    self.post_message(
                        channel=channel,
                        title="请在 Trakt 页面完成设备授权",
                        text=f"访问链接：{self._verification_url}\n输入激活码：{self._user_code}",
                        userid=user
                    )
                else:
                    self.post_message(
                        channel=channel,
                        title="发起设备授权失败",
                        text="请求 Trakt Device Code 失败，请检查网络、代理或 Client ID 配置",
                        userid=user
                    )
                return

            # Watchlist同步
            logger.info(f"收到命令，开始执行Trakt想看同步 ...")
            self.post_message(
                channel=event_data.get("channel"),
                title="开始同步Trakt想看 ...",
                userid=event_data.get("user")
            )

        # 执行同步
        self.sync()

        if event:
            self.post_message(
                channel=event.event_data.get("channel"),
                title="同步Trakt想看数据完成！",
                userid=event.event_data.get("user")
            )

    def get_api(self) -> List[Dict[str, Any]]:
        """注册API"""
        return [
            {
                "path": "/sync",
                "endpoint": self.api_sync,
                "methods": ["POST"],
                "summary": "触发Trakt想看同步"
            },
            {
                "path": "/sync_custom_lists",
                "endpoint": self.api_sync_custom_lists,
                "methods": ["POST"],
                "summary": "触发Trakt自定义列表同步"
            },
            {
                "path": "/delete_history",
                "endpoint": self.delete_history,
                "methods": ["GET"],
                "auth": "bear",
                "summary": "删除Trakt同步历史记录"
            },
            {
                "path": "/verify_public",
                "endpoint": self.api_verify_public,
                "methods": ["GET", "POST"],
                "auth": "bear",
                "summary": "验证Trakt公开用户名与Client ID连通性"
            },
            {
                "path": "/device/code",
                "endpoint": self.api_device_code,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "请求Trakt OAuth Device Code"
            },
            {
                "path": "/device/token",
                "endpoint": self.api_device_token,
                "methods": ["POST"],
                "auth": "bear",
                "summary": "轮询Trakt OAuth Device Token"
            }
        ]

    def __init_sync_stats(self) -> dict:
        """初始化同步统计数据"""
        return {
            "movies_added": 0,
            "shows_added": 0,
            "movies_exists": 0,
            "shows_exists": 0,
            "errors": 0
        }

    def __get_proxies(self) -> Optional[dict]:
        """
        获取代理配置
        :return: 代理配置字典，如果不使用代理则返回None
        """
        return settings.PROXY if self._use_proxy else None

    @staticmethod
    def _get_tmdb_type(mtype: Any) -> str:
        """Map MoviePilot media type values to TMDB URL path segments ('movie' or 'tv')."""
        if isinstance(mtype, MediaType):
            return "movie" if mtype == MediaType.MOVIE else "tv"
        val = str(mtype or "").strip()
        if val in ("电影", MediaType.MOVIE.value) or val.lower() == "movie":
            return "movie"
        if val in ("电视剧", MediaType.TV.value) or val.lower() in ("tv", "show", "series"):
            return "tv"
        return "movie"

    @staticmethod
    def _normalize_mtype_value(mtype: Any) -> Optional[str]:
        """Normalize media type labels into MoviePilot canonical MediaType values ('电影' / '电视剧')."""
        if mtype is None or mtype == "":
            return None
        if isinstance(mtype, MediaType):
            return mtype.value
        val = str(mtype).strip()
        if val in ("电影", MediaType.MOVIE.value) or val.lower() == "movie":
            return MediaType.MOVIE.value
        if val in ("电视剧", MediaType.TV.value) or val.lower() in ("tv", "show", "series"):
            return MediaType.TV.value
        return val

    def stop_service(self):
        """停止服务"""
        try:
            if self._device_poll_stop:
                self._device_poll_stop.set()
            if self._device_poll_thread and self._device_poll_thread.is_alive():
                self._device_poll_thread.join(timeout=2)
            self._device_poll_thread = None
            self._device_poll_stop = None
            if self._scheduler:
                self._scheduler.remove_all_jobs()
                if self._scheduler.running:
                    self._scheduler.shutdown()
                self._scheduler = None
        except Exception as e:
            logger.error(f"退出插件失败：{str(e)}")

    # ────────────────────────────────────────────────────────────────
    # 核心同步逻辑
    # ────────────────────────────────────────────────────────────────

    def __ensure_auth_ready(self, require_username_for_public: bool = True) -> bool:
        """Validate active auth_mode credentials and refresh OAuth token if in device mode."""
        if self._auth_mode == "public":
            if not self._client_id:
                logger.error("Trakt公开模式配置不完整：缺少 Client ID")
                return False
            if require_username_for_public and not self._trakt_username:
                logger.error("Trakt公开模式配置不完整：缺少 Trakt 用户名")
                return False
            return True

        if not self._client_id or not self._client_secret or not (self._refresh_token or self._access_token):
            logger.error("Trakt设备授权模式配置不完整，请检查 Client ID、Client Secret 并完成设备授权")
            return False

        if not self.__refresh_access_token():
            logger.error("Trakt access token刷新失败，同步终止")
            return False
        return True

    def __watchlist_urls(self) -> Tuple[str, str, str]:
        """Return watchlist endpoints based on the configured auth_mode."""
        if self._auth_mode == "public":
            encoded_user = quote(self._trakt_username.strip(), safe="")
            return (
                f"{self._api_base}/users/{encoded_user}/watchlist/movies",
                f"{self._api_base}/users/{encoded_user}/watchlist/shows",
                f"{self._api_base}/users/{encoded_user}/watchlist/seasons",
            )
        return (
            self._watchlist_movies_url,
            self._watchlist_shows_url,
            self._watchlist_seasons_url,
        )

    def __process_custom_lists(self, history: List[dict], stats: dict, new_subscribe_ids: List[int]):
        """Fetch and sync all configured custom lists, supporting movie, show, and season items."""
        list_configs = self._custom_lists.split(",")

        for list_config in list_configs:
            list_config = list_config.strip()
            if not list_config:
                continue

            username, list_id = self.__parse_list_config(list_config)
            if not username or not list_id:
                logger.error(f"无效的列表配置: {list_config}")
                stats["errors"] += 1
                continue

            logger.info(f"同步自定义列表: {username}/{list_id}")

            items = self.__get_custom_list_items(username, list_id)
            if not items:
                logger.warning(f"未获取到列表内容: {username}/{list_id}")
                continue

            logger.info(f"获取到 {len(items)} 个列表项")
            list_source = f"{username}/{list_id}"

            for item in items:
                try:
                    item_type = item.get("type")

                    if item_type == "movie":
                        movie_data = item.get("movie", {})
                        result = self.__sync_movie(movie_data, history, source=list_source)
                        if result:
                            if result.get("is_new"):
                                stats["movies_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["movies_exists"] += 1
                            history.append(result.get("history"))

                    elif item_type == "show":
                        show_data = item.get("show", {})
                        result = self.__sync_show(show_data, history, source=list_source)
                        if result:
                            if result.get("is_new"):
                                stats["shows_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["shows_exists"] += 1
                            history.append(result.get("history"))

                    elif item_type == "season":
                        show_data = item.get("show", {})
                        season_data = item.get("season") or {}
                        season_number = season_data.get("number")
                        if season_number is None:
                            logger.debug(f"跳过缺少季号的列表项: {show_data.get('title')}")
                            continue
                        result = self.__sync_season(show_data, int(season_number), history, source=list_source)
                        if result:
                            if result.get("is_new"):
                                stats["shows_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["shows_exists"] += 1
                            history.append(result.get("history"))

                    else:
                        logger.debug(f"跳过未知项目类型: {item_type}")

                except Exception as e:
                    logger.error(f"同步列表项失败: {str(e)}")
                    stats["errors"] += 1

    def sync(self):
        """
        同步Trakt想看列表
        """
        if not self.__ensure_auth_ready(require_username_for_public=True):
            return

        logger.info(f"开始同步Trakt想看列表（模式：{self._auth_mode}）...")

        # 读取历史记录
        history: List[dict] = self.get_data('history') or []

        # 统计数据
        stats = self.__init_sync_stats()

        # 收集本次新增的订阅 ID，用于末尾统一修正状态
        new_subscribe_ids: List[int] = []

        # 同步电影（根据 sync_type 判断是否需要同步）
        if self._sync_type in ["all", "movie"]:
            movies = self.__get_watchlist_movies()
            if movies:
                logger.info(f"获取到 {len(movies)} 部Trakt想看电影")
                for item in movies:
                    try:
                        movie_data = item.get("movie", {})
                        result = self.__sync_movie(movie_data, history, source="watchlist")
                        if result:
                            if result.get("is_new"):
                                stats["movies_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["movies_exists"] += 1
                            history.append(result.get("history"))
                    except Exception as e:
                        logger.error(f"同步电影失败: {str(e)}")
                        stats["errors"] += 1

        # 同步剧集（整剧）（根据 sync_type 判断是否需要同步）
        if self._sync_type in ["all", "tv", "show"]:
            shows = self.__get_watchlist_shows()
            if shows:
                logger.info(f"获取到 {len(shows)} 部Trakt想看剧集（整剧）")
                for item in shows:
                    try:
                        show_data = item.get("show", {})
                        result = self.__sync_show(show_data, history, source="watchlist")
                        if result:
                            if result.get("is_new"):
                                stats["shows_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["shows_exists"] += 1
                            history.append(result.get("history"))
                    except Exception as e:
                        logger.error(f"同步剧集失败: {str(e)}")
                        stats["errors"] += 1

        # 同步单季（根据 sync_type 判断是否需要同步）
        if self._sync_type in ["all", "tv", "season"]:
            seasons = self.__get_watchlist_seasons()
            if seasons:
                logger.info(f"获取到 {len(seasons)} 个Trakt想看单季")
                for item in seasons:
                    try:
                        show_data = item.get("show", {})
                        season_number = (item.get("season") or {}).get("number")
                        if season_number is None:
                            continue
                        result = self.__sync_season(show_data, int(season_number), history, source="watchlist")
                        if result:
                            if result.get("is_new"):
                                stats["shows_added"] += 1
                                if result.get("subscribe_id"):
                                    new_subscribe_ids.append(result["subscribe_id"])
                            else:
                                stats["shows_exists"] += 1
                            history.append(result.get("history"))
                    except Exception as e:
                        logger.error(f"同步单季失败: {str(e)}")
                        stats["errors"] += 1

        # 同步自定义列表
        if self._custom_lists:
            logger.info("开始同步Trakt自定义列表...")
            self.__process_custom_lists(history, stats, new_subscribe_ids)

        # 修正本次新增订阅的状态（等待异步事件处理完毕后统一修正）
        if new_subscribe_ids:
            self.__fix_subscribe_states(new_subscribe_ids)

        # 更新上次同步时间
        self._last_sync_time = datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")
        self.__update_config()

        # 保存历史记录
        self.save_data('history', history)

        # 发送通知
        if self._notify:
            self.__send_notification(stats)

        logger.info(f"Trakt想看同步完成: 新增电影 {stats['movies_added']} 部，"
                   f"新增剧集 {stats['shows_added']} 部，"
                   f"已存在电影 {stats['movies_exists']} 部，"
                   f"已存在剧集 {stats['shows_exists']} 部，"
                   f"错误 {stats['errors']} 个")

    def __clear_device_flow_state(self):
        self._device_code = ""
        self._user_code = ""
        self._verification_url = ""
        self._device_expires_at = None
        self._device_interval = 5

    def __save_token_data(self, token_data: dict):
        """Store OAuth tokens and compute expiry from created_at + expires_in."""
        self._access_token = str(token_data.get("access_token") or "")
        new_refresh = token_data.get("refresh_token")
        if new_refresh:
            self._refresh_token = str(new_refresh)

        now_ts = int(time.time())
        raw_created = token_data.get("created_at")
        try:
            created_at = int(raw_created) if raw_created is not None else now_ts
        except (TypeError, ValueError):
            created_at = now_ts

        raw_expires_in = token_data.get("expires_in")
        try:
            expires_in = int(raw_expires_in) if raw_expires_in is not None else 86400
        except (TypeError, ValueError):
            expires_in = 86400

        self._token_created_at = created_at
        self._token_expires_in = expires_in
        self._token_expires_at = datetime.datetime.fromtimestamp(created_at + expires_in, tz=pytz.UTC)

    def __needs_token_refresh(self, now_ts: Optional[float] = None) -> bool:
        """Return True if access token is missing or remaining lifetime < max(3600, int(expires_in * 0.15))."""
        if not self._access_token:
            return True
        current_ts = time.time() if now_ts is None else float(now_ts)
        if self._token_created_at is not None and self._token_expires_in is not None:
            expires_ts = int(self._token_created_at) + int(self._token_expires_in)
            expires_in = int(self._token_expires_in)
        elif self._token_expires_at is not None:
            expires_dt = self._token_expires_at
            if expires_dt.tzinfo is None:
                expires_dt = expires_dt.replace(tzinfo=pytz.UTC)
            expires_ts = expires_dt.timestamp()
            expires_in = int(self._token_expires_in or 86400)
        else:
            return True

        remaining = expires_ts - current_ts
        threshold = max(3600, int(expires_in * 0.15))
        return remaining < threshold

    def __request_device_code(self) -> Tuple[bool, Dict[str, Any]]:
        """Request a Trakt OAuth Device Code (POST /oauth/device/code)."""
        if not self._client_id:
            return False, {"message": "缺少 Client ID"}
        try:
            response = RequestUtils(
                headers={
                    "Content-Type": "application/json",
                    "trakt-api-version": self._api_version,
                    "trakt-api-key": self._client_id,
                },
                proxies=self.__get_proxies(),
            ).post_res(
                url=self._device_code_url,
                json={"client_id": self._client_id},
            )
            if not response or response.status_code != 200:
                status = response.status_code if response else "No response"
                logger.error(f"获取 Trakt Device Code 失败: {status}")
                return False, {"message": f"请求设备码失败: HTTP {status}"}

            data = response.json() or {}
            device_code = str(data.get("device_code") or "")
            user_code = str(data.get("user_code") or "")
            verification_url = str(data.get("verification_url") or "https://trakt.tv/activate")
            if urlparse(verification_url).scheme != "https":
                verification_url = "https://trakt.tv/activate"
            expires_in = int(data.get("expires_in") or 600)
            interval = max(1, int(data.get("interval") or 5))

            if not device_code or not user_code:
                return False, {"message": "Trakt 返回设备码数据不完整"}

            self._device_code = device_code
            self._user_code = user_code
            self._verification_url = verification_url
            self._device_expires_at = time.time() + expires_in
            self._device_interval = interval
            self.__update_config()

            logger.info("=" * 60)
            logger.info(f"请访问 {verification_url} 并输入设备激活码：{user_code}（有效期 {expires_in} 秒）")
            logger.info("=" * 60)

            return True, {
                "user_code": user_code,
                "verification_url": verification_url,
                "expires_in": expires_in,
                "interval": interval,
            }
        except Exception as e:
            logger.error(f"请求 Trakt Device Code 异常: {str(e)}")
            return False, {"message": "请求设备码异常"}

    def __poll_device_token_once(self) -> Tuple[str, str]:
        """Poll Trakt OAuth Device Token once (POST /oauth/device/token)."""
        if not self._device_code or not self._client_id or not self._client_secret:
            return "error", "缺少 device_code、Client ID 或 Client Secret"
        try:
            response = RequestUtils(
                headers={
                    "Content-Type": "application/json",
                    "trakt-api-version": self._api_version,
                    "trakt-api-key": self._client_id,
                },
                proxies=self.__get_proxies(),
            ).post_res(
                url=self._device_token_url,
                json={
                    "code": self._device_code,
                    "client_id": self._client_id,
                    "client_secret": self._client_secret,
                },
            )
            if not response:
                return "error", "无响应"

            status = response.status_code
            if status == 200:
                token_data = response.json() or {}
                self.__save_token_data(token_data)
                self.__clear_device_flow_state()
                self.__update_config()
                logger.info(f"Trakt 设备授权成功！Token 有效期至 {self._token_expires_at.isoformat()}")
                if self._notify:
                    self.post_message(
                        mtype=NotificationType.SiteMessage,
                        title="Trakt设备授权成功",
                        text=f"授权完成，Token 有效期至 {self._token_expires_at.strftime('%Y-%m-%d %H:%M:%S')}",
                    )
                return "authorized", "设备授权成功"

            if status == 400:
                return "pending", "等待用户在 Trakt 页面输入激活码完成授权"
            if status == 404:
                self.__clear_device_flow_state()
                self.__update_config()
                return "invalid", "设备码无效或不存在，请重新发起授权"
            if status == 409:
                self.__clear_device_flow_state()
                self.__update_config()
                return "conflict", "设备码已被使用，请重新发起授权"
            if status == 410:
                self.__clear_device_flow_state()
                self.__update_config()
                return "expired", "设备码已过期，请重新发起授权"
            if status == 418:
                self.__clear_device_flow_state()
                self.__update_config()
                return "denied", "用户已拒绝授权"
            if status == 429:
                retry_after = None
                if hasattr(response, "headers") and response.headers:
                    retry_after = response.headers.get("Retry-After")
                try:
                    self._device_interval = max(self._device_interval + 2, int(retry_after)) if retry_after else self._device_interval * 2
                except (TypeError, ValueError):
                    self._device_interval = min(60, self._device_interval * 2)
                return "slow_down", f"轮询过快，已调整间隔为 {self._device_interval} 秒"

            return "error", f"轮询失败: HTTP {status}"
        except Exception as e:
            logger.error(f"轮询 Trakt Device Token 异常: {str(e)}")
            return "error", "轮询异常"

    def __start_device_flow_async(self) -> bool:
        """Initiate Device Flow and poll in a stoppable background daemon thread."""
        ok, info = self.__request_device_code()
        if not ok:
            return False

        if self._notify:
            self.post_message(
                mtype=NotificationType.SiteMessage,
                title="Trakt设备授权码已生成",
                text=f"请在 {info['expires_in']} 秒内访问 {info['verification_url']} 并输入激活码：{info['user_code']}",
            )

        if self._device_poll_stop:
            self._device_poll_stop.set()
        stop_event = threading.Event()
        self._device_poll_stop = stop_event

        def _poll_loop():
            while not stop_event.is_set():
                if self._device_expires_at and time.time() >= self._device_expires_at:
                    self.__clear_device_flow_state()
                    self.__update_config()
                    logger.warning("Trakt 设备授权码已过期，停止轮询")
                    break
                wait_seconds = max(1, int(self._device_interval or 5))
                if stop_event.wait(wait_seconds):
                    break
                state, _ = self.__poll_device_token_once()
                if state in ("authorized", "invalid", "conflict", "expired", "denied"):
                    break

        thread = threading.Thread(target=_poll_loop, name="TraktDevicePoll", daemon=True)
        self._device_poll_thread = thread
        thread.start()
        return True

    def __refresh_access_token(self, force: bool = False) -> bool:
        """
        刷新 Trakt access token（基于 created_at + expires_in 动态判断剩余寿命）
        :return: 是否成功
        """
        if self._auth_mode != "device":
            return True

        if not force and not self.__needs_token_refresh():
            logger.debug("Access token未接近过期阈值，无需刷新")
            return True

        if not self._refresh_token or not self._client_id or not self._client_secret:
            logger.error("缺乏 Refresh Token 或应用密钥，无法刷新 Token")
            return False

        logger.info("正在刷新Trakt access token...")

        try:
            response = RequestUtils(
                headers={"Content-Type": "application/json"},
                proxies=self.__get_proxies()
            ).post_res(
                url=self._oauth_url,
                json={
                    "refresh_token": self._refresh_token,
                    "client_id": self._client_id,
                    "client_secret": self._client_secret,
                    "grant_type": "refresh_token"
                }
            )

            if not response or response.status_code != 200:
                error_msg = f"Token刷新失败: {response.status_code if response else 'No response'}"
                logger.error(error_msg)

                if self._notify:
                    self.post_message(
                        mtype=NotificationType.SiteMessage,
                        title="Trakt Token失效",
                        text="Token已失效，请在插件配置开启「发起设备授权」或发送 /trakt_auth 重新授权"
                    )
                return False

            token_data = response.json() or {}
            self.__save_token_data(token_data)
            self.__update_config()

            logger.info(f"Access token刷新成功，有效期至 {self._token_expires_at.isoformat()}")
            return True

        except Exception as e:
            logger.error(f"Token刷新异常: {str(e)}")
            if self._notify:
                self.post_message(
                    mtype=NotificationType.SiteMessage,
                    title="Trakt Token失效",
                    text="Token刷新异常，请在插件配置开启「发起设备授权」或发送 /trakt_auth 重新授权"
                )
            return False

    def __make_trakt_api_call(self, url: str, desc: str) -> Optional[List[dict]]:
        """
        统一的Trakt API调用方法
        :param url: API URL
        :param desc: 描述（用于日志）
        :return: API响应数据
        """
        try:
            headers = {
                "Content-Type": "application/json",
                "trakt-api-version": self._api_version,
                "trakt-api-key": self._client_id,
            }
            if self._auth_mode == "device" and self._access_token:
                headers["Authorization"] = f"Bearer {self._access_token}"

            response = RequestUtils(
                headers=headers,
                proxies=self.__get_proxies()
            ).get_res(url=url)

            if response and response.status_code == 401 and self._auth_mode == "device" and self._refresh_token:
                if self.__refresh_access_token(force=True):
                    headers["Authorization"] = f"Bearer {self._access_token}"
                    response = RequestUtils(
                        headers=headers,
                        proxies=self.__get_proxies()
                    ).get_res(url=url)

            if not response or response.status_code != 200:
                logger.error(f"获取{desc}失败: {response.status_code if response else 'No response'}")
                return None

            return response.json()

        except Exception as e:
            logger.error(f"获取{desc}异常: {str(e)}")
            return None

    def __get_watchlist_movies(self) -> Optional[List[dict]]:
        """获取Trakt想看电影列表"""
        movies_url, _, _ = self.__watchlist_urls()
        return self.__make_trakt_api_call(movies_url, "想看电影")

    def __get_watchlist_shows(self) -> Optional[List[dict]]:
        """获取Trakt想看剧集列表（整剧）"""
        _, shows_url, _ = self.__watchlist_urls()
        return self.__make_trakt_api_call(shows_url, "想看剧集（整剧）")

    def __get_watchlist_seasons(self) -> Optional[List[dict]]:
        """获取Trakt想看单季列表"""
        _, _, seasons_url = self.__watchlist_urls()
        return self.__make_trakt_api_call(seasons_url, "想看单季")

    def __get_custom_list_items(self, username: str, list_id: str) -> Optional[List[dict]]:
        """
        获取Trakt自定义列表内容
        :param username: Trakt用户名
        :param list_id: 列表ID或slug
        :return: 列表项
        """
        encoded_user = quote(username, safe="")
        encoded_list = quote(list_id, safe="")
        url = f"{self._api_base}/users/{encoded_user}/lists/{encoded_list}/items"
        return self.__make_trakt_api_call(url, f"自定义列表 {username}/{list_id}")

    def __sync_media(self, media_data: dict, media_type: MediaType, history: List[dict] = None, source: str = "watchlist") -> Optional[dict]:
        """
        同步单个媒体（电影或剧集）
        :param media_data: 媒体数据
        :param media_type: 媒体类型（MediaType.MOVIE 或 MediaType.TV）
        :param history: 历史记录列表
        :param source: 来源标识（watchlist 或自定义列表名称）
        :return: 返回包含is_new和history的字典，或None
        """
        media_type_name = "电影" if media_type == MediaType.MOVIE else "剧集"
        title = media_data.get("title")
        year = media_data.get("year")
        ids = media_data.get("ids", {})
        tmdb_id = ids.get("tmdb")

        if not tmdb_id:
            logger.debug(f"{media_type_name} {title} ({year}) 缺少TMDB ID，跳过")
            return None

        # 检查是否已处理过（按 tmdbid + 媒体类型 + 整剧/电影去重）
        if history and any(
            h.get("tmdbid") == tmdb_id
            and h.get("season") is None
            and (
                not h.get("type")
                or self._normalize_mtype_value(h.get("type")) == media_type.value
            )
            for h in history
        ):
            logger.debug(f"{media_type_name} {title} ({year}) 已处理过，跳过")
            return None

        logger.debug(f"处理{media_type_name}: {title} ({year}) [TMDB: {tmdb_id}]")

        # 识别媒体信息
        meta = MetaInfo(title)
        meta.year = str(year) if year else None
        meta.type = media_type

        mediainfo = self.chain.recognize_media(meta=meta, tmdbid=tmdb_id)
        if not mediainfo:
            logger.warning(f"无法识别{media_type_name}: {title} ({year})")
            return None

        # 检查是否已存在
        downloadchain = DownloadChain()
        exist_flag, no_exists = downloadchain.get_no_exists_info(meta=meta, mediainfo=mediainfo)

        subscribe_id = None
        if exist_flag:
            exist_msg = "媒体库中已存在" if media_type == MediaType.MOVIE else "媒体库中已完整"
            logger.debug(f'{mediainfo.title_year} {exist_msg}')
            action = "exist"
            is_new = False
        elif self.__is_subscribed(tmdb_id):
            logger.debug(f'{mediainfo.title_year} 已在订阅中，跳过')
            action = "subscribe"
            is_new = False
        else:
            # 添加订阅
            subscribe_id = self.__add_subscribe(mediainfo, meta)
            is_new = subscribe_id is not None
            if is_new:
                action = "subscribe" if self._add_and_enable else "add"
            else:
                action = "exist"

        # 存储历史记录
        history_item = {
            "action": action,
            "title": mediainfo.title_year,
            "type": mediainfo.type.value,
            "year": mediainfo.year,
            "poster": mediainfo.get_poster_image(),
            "overview": mediainfo.overview,
            "tmdbid": tmdb_id,
            "source": source,  # 来源：watchlist 或自定义列表名称
            "time": datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")
        }

        return {
            "is_new": is_new,
            "subscribe_id": subscribe_id,
            "history": history_item
        }

    def __sync_movie(self, movie_data: dict, history: List[dict] = None, source: str = "watchlist") -> Optional[dict]:
        """同步单个电影"""
        return self.__sync_media(movie_data, MediaType.MOVIE, history, source)

    def __sync_show(self, show_data: dict, history: List[dict] = None, source: str = "watchlist") -> Optional[dict]:
        """同步单个剧集（整剧）"""
        return self.__sync_media(show_data, MediaType.TV, history, source)

    def __sync_season(self, show_data: dict, season_number: int, history: List[dict] = None, source: str = "watchlist") -> Optional[dict]:
        """
        同步单个单季
        :param show_data: 剧集数据
        :param season_number: 季号
        :param history: 历史记录列表
        :param source: 来源标识
        :return: 返回包含is_new和history的字典，或None
        """
        title = show_data.get("title")
        year = show_data.get("year")
        ids = show_data.get("ids", {})
        tmdb_id = ids.get("tmdb")

        if not tmdb_id:
            logger.debug(f"剧集 {title} ({year}) 第{season_number}季 缺少TMDB ID，跳过")
            return None

        # 检查是否已处理过（使用tmdb_id+season作为唯一标识）
        season_key = f"{tmdb_id}_S{season_number}"
        if history and season_key in [f"{h.get('tmdbid')}_S{h.get('season')}" for h in history if h.get('season') is not None]:
            logger.debug(f"剧集 {title} ({year}) 第{season_number}季 已处理过，跳过")
            return None

        logger.debug(f"处理单季: {title} ({year}) 第{season_number}季 [TMDB: {tmdb_id}]")

        # 识别媒体信息
        meta = MetaInfo(title)
        meta.year = str(year) if year else None
        meta.type = MediaType.TV
        meta.begin_season = season_number

        mediainfo = self.chain.recognize_media(meta=meta, tmdbid=tmdb_id)
        if not mediainfo:
            logger.warning(f"无法识别剧集: {title} ({year}) 第{season_number}季")
            return None

        # 检查是否已存在
        downloadchain = DownloadChain()
        exist_flag, no_exists = downloadchain.get_no_exists_info(meta=meta, mediainfo=mediainfo)

        subscribe_id = None
        if exist_flag:
            logger.debug(f'{mediainfo.title_year} 第{season_number}季 媒体库中已存在')
            action = "exist"
            is_new = False
        elif self.__is_subscribed(tmdb_id, season=season_number):
            logger.debug(f'{mediainfo.title_year} 第{season_number}季 已在订阅中，跳过')
            action = "subscribe"
            is_new = False
        else:
            # 添加订阅
            subscribe_id = self.__add_subscribe(mediainfo, meta)
            is_new = subscribe_id is not None
            if is_new:
                action = "subscribe" if self._add_and_enable else "add"
            else:
                action = "exist"

        # 存储历史记录
        history_item = {
            "action": action,
            "title": f"{mediainfo.title_year} 第{season_number}季",
            "type": mediainfo.type.value,
            "year": mediainfo.year,
            "season": season_number,
            "poster": mediainfo.get_poster_image(),
            "overview": mediainfo.overview,
            "tmdbid": tmdb_id,
            "source": source,
            "time": datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")
        }

        return {
            "is_new": is_new,
            "subscribe_id": subscribe_id,
            "history": history_item
        }

    def __is_subscribed(self, tmdb_id: int, season: int = None) -> bool:
        """
        检查是否已有订阅（包含暂停状态，使用与 SubscribeChain 相同的查找方式）
        :param tmdb_id: TMDB ID
        :param season: 季号（剧集用），None 表示不限季
        :return: 是否已有订阅
        """
        return SubscribeOper().exists(tmdbid=tmdb_id, season=season)

    def __add_subscribe(self, mediainfo, meta) -> Optional[int]:
        """
        添加订阅，根据 add_and_enable 决定初始状态
        :return: 成功返回 subscribe_id，失败返回 None
        """
        try:
            desired_state = 'N' if self._add_and_enable else 'S'
            logger.info(f"添加订阅: {mediainfo.title_year}, desired_state={desired_state}")

            subscribe_id, msg = SubscribeChain().add(
                title=mediainfo.title,
                year=mediainfo.year,
                mtype=mediainfo.type,
                tmdbid=mediainfo.tmdb_id,
                season=meta.begin_season if mediainfo.type == MediaType.TV else None,
                exist_ok=True,
                username="Trakt想看",
                state=desired_state
            )
            if subscribe_id:
                status_text = "激活" if desired_state == 'N' else "暂停"
                logger.info(f"添加订阅成功: {mediainfo.title_year} (id={subscribe_id}, {status_text})")
                return subscribe_id
            else:
                logger.error(f"添加订阅失败: {mediainfo.title_year} - {msg}")
                return None
        except Exception as e:
            logger.error(f"添加订阅异常: {mediainfo.title_year} - {str(e)}")
            return None

    def __fix_subscribe_states(self, subscribe_ids: List[int]):
        """
        批量修正本次新增订阅的状态
        在 sync() 末尾调用，此时异步事件（如订阅助手的自动暂停）已处理完毕
        """
        if not subscribe_ids:
            return

        desired_state = 'N' if self._add_and_enable else 'S'
        fixed_count = 0

        for sid in subscribe_ids:
            try:
                subscribe = SubscribeOper().get(sid)
                if subscribe and subscribe.state != desired_state:
                    SubscribeOper().update(sid, {'state': desired_state})
                    logger.info(f"订阅状态已修正: {subscribe.name} (id={sid}), "
                                f"{subscribe.state} -> {desired_state}")
                    fixed_count += 1
            except Exception as e:
                logger.error(f"修正订阅状态异常: id={sid} - {str(e)}")

        if fixed_count:
            logger.info(f"共修正 {fixed_count} 个订阅的状态为 {'激活' if desired_state == 'N' else '暂停'}")
        else:
            logger.debug(f"本次新增的 {len(subscribe_ids)} 个订阅状态均符合预期")

    def __send_notification(self, stats: dict):
        """
        发送通知
        :param stats: 统计数据
        """
        total_added = stats["movies_added"] + stats["shows_added"]
        if total_added == 0 and stats["errors"] == 0:
            return

        text_parts = []
        if stats["movies_added"] > 0:
            text_parts.append(f"新增电影：{stats['movies_added']} 部")
        if stats["shows_added"] > 0:
            text_parts.append(f"新增剧集：{stats['shows_added']} 部")
        if stats["movies_exists"] > 0 or stats["shows_exists"] > 0:
            text_parts.append(f"已存在：{stats['movies_exists'] + stats['shows_exists']} 部")
        if stats["errors"] > 0:
            text_parts.append(f"错误：{stats['errors']} 个")

        text = "\n".join(text_parts)

        self.post_message(
            mtype=NotificationType.Subscribe,
            title="Trakt想看同步完成",
            text=text
        )

    def get_actions(self) -> List[Dict[str, Any]]:
        """
        注册工作流动作
        """
        return [
            {
                "id": "trakt_sync",
                "name": "同步Trakt想看",
                "func": self.action_sync,
                "kwargs": {}
            },
            {
                "id": "trakt_sync_custom_lists",
                "name": "同步Trakt自定义列表",
                "func": self.action_sync_custom_lists,
                "kwargs": {}
            }
        ]

    def __api_wrapper(self, apikey: str, func_name: str, func_callable, *args, **kwargs):
        """
        API调用统一包装器
        :param apikey: API密钥
        :param func_name: 功能名称
        :param func_callable: 要调用的函数
        :param args: 函数参数
        :param kwargs: 函数关键字参数
        :return: Response对象
        """
        from app import schemas

        if not settings.API_TOKEN or not hmac.compare_digest(str(apikey or ""), str(settings.API_TOKEN)):
            return schemas.Response(success=False, message="API密钥错误")

        try:
            logger.info(f"通过API触发{func_name}")
            func_callable(*args, **kwargs)
            return schemas.Response(success=True, message=f"{html.escape(str(func_name))}任务已启动")
        except Exception as e:
            logger.error(f"API {func_name}失败: {str(e)}")
            return schemas.Response(success=False, message=f"{html.escape(str(func_name))}失败: {html.escape(str(e))}")

    def api_sync(self, apikey: str):
        """API端点：触发同步"""
        return self.__api_wrapper(apikey, "Trakt想看同步", self.sync)

    def api_sync_custom_lists(self, apikey: str):
        """API端点：触发自定义列表同步"""
        return self.__api_wrapper(apikey, "Trakt自定义列表同步", self.sync_custom_lists)

    def api_verify_public(self, client_id: Optional[str] = None, trakt_username: Optional[str] = None):
        """API端点：验证公开模式下的 Client ID 与 Trakt 用户名是否可访问公开 Watchlist"""
        from app import schemas

        cid = str(client_id or self._client_id or "").strip()
        username = str(trakt_username or self._trakt_username or "").strip()

        if not cid or not username:
            return schemas.Response(success=False, message="请提供有效的 Client ID 和 Trakt 用户名")

        if any(ch in username for ch in ("/", "\\", "?", "#", " ")) or ".." in username:
            return schemas.Response(success=False, message="Trakt 用户名包含非法字符")

        safe_username = html.escape(username, quote=True)
        url = f"{self._api_base}/users/{quote(username, safe='')}/watchlist/movies?limit=1"
        try:
            response = RequestUtils(
                headers={
                    "Content-Type": "application/json",
                    "trakt-api-version": self._api_version,
                    "trakt-api-key": cid,
                },
                proxies=self.__get_proxies(),
            ).get_res(url=url)

            if not response:
                return schemas.Response(success=False, message="请求 Trakt API 无响应，请检查网络或代理设置")
            if response.status_code == 200:
                return schemas.Response(
                    success=True,
                    message=f"验证成功：可正常访问 {safe_username} 的公开 Watchlist",
                    data={"trakt_username": safe_username},
                )
            if response.status_code in (401, 403):
                return schemas.Response(
                    success=False,
                    message=f"验证失败 (HTTP {response.status_code})：Client ID 无效，或 {safe_username} 为私密账号",
                )
            if response.status_code == 404:
                return schemas.Response(
                    success=False,
                    message=f"验证失败 (HTTP 404)：未找到 Trakt 用户 {safe_username}",
                )
            return schemas.Response(
                success=False,
                message=f"验证失败：HTTP {response.status_code}",
            )
        except Exception as e:
            logger.error(f"验证公开账号失败: {str(e)}")
            return schemas.Response(success=False, message=f"验证异常: {html.escape(str(e), quote=True)}")

    def api_device_code(self, auto_poll: bool = False):
        """API端点：发起 OAuth Device Flow 获取 device_code / user_code"""
        from app import schemas

        if not self._client_id:
            return schemas.Response(success=False, message="缺少 Client ID")

        if auto_poll and self._client_secret:
            ok = self.__start_device_flow_async()
            if ok:
                return schemas.Response(
                    success=True,
                    message="设备授权码已生成并开始后台轮询",
                    data={
                        "user_code": html.escape(self._user_code, quote=True),
                        "verification_url": html.escape(self._verification_url, quote=True),
                        "interval": self._device_interval,
                    },
                )
            return schemas.Response(success=False, message="请求设备授权码失败")

        ok, info = self.__request_device_code()
        if not ok:
            return schemas.Response(success=False, message=html.escape(str(info.get("message", "请求失败")), quote=True))
        return schemas.Response(
            success=True,
            message="设备授权码已生成",
            data={
                "user_code": html.escape(str(info.get("user_code", "")), quote=True),
                "verification_url": html.escape(str(info.get("verification_url", "")), quote=True),
                "expires_in": info.get("expires_in"),
                "interval": info.get("interval"),
            },
        )

    def api_device_token(self):
        """API端点：轮询一次 Trakt Device Token 状态"""
        from app import schemas

        state, message = self.__poll_device_token_once()
        return schemas.Response(
            success=(state == "authorized"),
            message=html.escape(str(message), quote=True),
            data={"status": state},
        )

    def __action_wrapper(self, action_content, func_name: str, func_callable, *args, **kwargs):
        """
        工作流动作统一包装器
        :param action_content: 动作内容
        :param func_name: 功能名称
        :param func_callable: 要调用的函数
        :param args: 函数参数
        :param kwargs: 函数关键字参数
        :return: (是否成功, 动作内容)
        """
        try:
            logger.info(f"工作流触发{func_name}")
            func_callable(*args, **kwargs)
            return True, action_content
        except Exception as e:
            logger.error(f"工作流{func_name}失败: {str(e)}")
            return False, action_content

    def action_sync(self, action_content):
        """工作流动作：同步Trakt想看"""
        return self.__action_wrapper(action_content, "Trakt想看同步", self.sync)

    def action_sync_custom_lists(self, action_content):
        """工作流动作：同步Trakt自定义列表"""
        return self.__action_wrapper(action_content, "Trakt自定义列表同步", self.sync_custom_lists)

    def sync_custom_lists(self):
        """
        同步Trakt自定义列表
        """
        if not self._custom_lists:
            logger.warning("未配置自定义列表，跳过同步")
            return

        if not self.__ensure_auth_ready(require_username_for_public=False):
            return

        logger.info(f"开始同步Trakt自定义列表（模式：{self._auth_mode}）...")

        # 读取历史记录
        history: List[dict] = self.get_data('history') or []

        # 统计数据
        stats = self.__init_sync_stats()

        # 收集本次新增的订阅 ID，用于末尾统一修正状态
        new_subscribe_ids: List[int] = []

        # 解析并处理所有自定义列表（含电影、整剧和单季）
        self.__process_custom_lists(history, stats, new_subscribe_ids)

        # 修正本次新增订阅的状态
        if new_subscribe_ids:
            self.__fix_subscribe_states(new_subscribe_ids)

        # 更新上次同步时间
        self._last_sync_time = datetime.datetime.now().strftime("%Y-%m-%d %H:%M:%S")
        self.__update_config()

        # 保存历史记录
        self.save_data('history', history)

        # 发送通知
        if self._notify:
            self.__send_notification(stats)

        logger.info(f"Trakt自定义列表同步完成: 新增电影 {stats['movies_added']} 部，"
                   f"新增剧集 {stats['shows_added']} 部，"
                   f"已存在电影 {stats['movies_exists']} 部，"
                   f"已存在剧集 {stats['shows_exists']} 部，"
                   f"错误 {stats['errors']} 个")

    def __parse_list_config(self, config: str) -> Tuple[Optional[str], Optional[str]]:
        """
        解析列表配置
        :param config: username/list_id 或 https://trakt.tv/users/username/lists/list_id
        :return: (username, list_id)
        """
        try:
            # 如果是URL格式
            if config.startswith("http"):
                # https://trakt.tv/users/username/lists/list_id
                parts = config.rstrip("/").split("/")
                if len(parts) >= 6 and "users" in parts and "lists" in parts:
                    users_index = parts.index("users")
                    lists_index = parts.index("lists")
                    username = parts[users_index + 1].strip()
                    list_id = parts[lists_index + 1].strip()
                else:
                    return None, None
            else:
                # username/list_id 格式
                parts = config.split("/")
                if len(parts) == 2:
                    username = parts[0].strip()
                    list_id = parts[1].strip()
                else:
                    return None, None

            if not username or not list_id:
                return None, None
            if any(".." in p or any(c.isspace() for c in p) for p in (username, list_id)):
                return None, None
            return username, list_id

        except Exception as e:
            logger.error(f"解析列表配置失败: {config} - {str(e)}")
            return None, None

    def delete_history(
        self,
        tmdbid: str,
        mtype: Optional[str] = None,
        season: Optional[int] = None,
        delete_subscribe: bool = False,
        apikey: Optional[str] = None,
    ):
        """
        删除同步历史记录，按 (tmdbid, mtype, season) 精确匹配；
        当 delete_subscribe=True 时，仅删除匹配的对应季订阅（或整剧/电影订阅）。
        """
        from app import schemas

        if apikey is not None and (
            not settings.API_TOKEN or not hmac.compare_digest(str(apikey), str(settings.API_TOKEN))
        ):
            return schemas.Response(success=False, message="API密钥错误")

        try:
            norm_season = int(season) if season not in (None, "") else None
        except (TypeError, ValueError):
            return schemas.Response(success=False, message="无效的季号参数")

        norm_mtype = self._normalize_mtype_value(mtype)

        # 历史记录
        historys = self.get_data('history')
        if not historys:
            return schemas.Response(success=False, message="未找到历史记录")

        def _matches(h: dict) -> bool:
            if str(h.get("tmdbid")) != str(tmdbid):
                return False
            if norm_mtype is not None:
                h_type = self._normalize_mtype_value(h.get("type"))
                if h_type != norm_mtype:
                    return False
            h_season = h.get("season")
            try:
                h_norm_season = int(h_season) if h_season not in (None, "") else None
            except (TypeError, ValueError):
                h_norm_season = None
            return h_norm_season == norm_season

        target_history = next((h for h in historys if _matches(h)), None)
        if not target_history:
            return schemas.Response(success=False, message="未找到指定记录")

        # 仅删除匹配 (tmdbid, mtype, season) 的记录
        remaining_historys = [h for h in historys if not _matches(h)]
        self.save_data('history', remaining_historys)

        if not delete_subscribe:
            return schemas.Response(success=True, message="历史记录已删除")

        # 可选删除对应的精确订阅（电影/整剧/指定单季）
        effective_mtype = norm_mtype or self._normalize_mtype_value(target_history.get("type"))
        try:
            subscribeoper = SubscribeOper()
            subscribes = subscribeoper.list_by_tmdbid(tmdbid=int(tmdbid))
            if subscribes:
                for subscribe in subscribes:
                    sub_type = self._normalize_mtype_value(getattr(subscribe, "type", None))
                    if effective_mtype is not None and sub_type is not None and sub_type != effective_mtype:
                        continue
                    sub_season = getattr(subscribe, "season", None)
                    try:
                        sub_norm_season = int(sub_season) if sub_season not in (None, "") else None
                    except (TypeError, ValueError):
                        sub_norm_season = None
                    if sub_norm_season != norm_season:
                        continue
                    subscribeoper.delete(subscribe.id)
                    logger.info(
                        f"已删除订阅: {target_history.get('title')} "
                        f"(TMDB: {tmdbid}, 类型: {effective_mtype}, 季: {norm_season})"
                    )
        except Exception as e:
            logger.error(f"删除订阅失败: {str(e)}")
            return schemas.Response(
                success=True,
                message=f"历史记录已删除，但订阅删除失败: {html.escape(str(e), quote=True)}",
            )

        return schemas.Response(success=True, message="历史记录和对应订阅已删除")
