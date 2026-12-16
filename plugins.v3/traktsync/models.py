# -*- coding: utf-8 -*-
"""
TraktSync V3 数据模型、常量与安全/格式化辅助工具。
"""

import re
from typing import Any, List, Optional, Sequence, Tuple
from urllib.parse import urlparse

from pydantic import BaseModel, Field

from app.sdk.config import settings
from app.sdk.media import normalize_media_source
from app.schemas.types import MediaSource, MediaType

# ── 常量 ──────────────────────────────────────────────────────────
AUTH_MODE_PUBLIC = "public"
AUTH_MODE_DEVICE = "device"
VALID_AUTH_MODES = {AUTH_MODE_PUBLIC, AUTH_MODE_DEVICE}

SYNC_TYPES = {"all", "movie", "tv", "show", "season"}
DEFAULT_CRON = "0 8 * * *"
TRAKT_API_BASE = "https://api.trakt.tv"
TRAKT_API_VERSION = "2"
TRAKT_ACTIVATE_URL = "https://trakt.tv/activate"

_TOKEN_JSON_RE = re.compile(
    r'("(?:access_token|refresh_token|client_secret|device_code|apikey|api_key|api_token)"\s*:\s*")[^"]*(")',
    re.IGNORECASE,
)
_TOKEN_PARAM_RE = re.compile(
    r"((?:access_token|refresh_token|client_secret|device_code|apikey|api_key|api_token)=)[^&\s]+",
    re.IGNORECASE,
)
_BEARER_RE = re.compile(r"(Bearer\s+)[A-Za-z0-9._\-+/=]{6,}", re.IGNORECASE)
_TRAKT_KEY_HEADER_RE = re.compile(
    r'("(?:trakt-api-key|authorization)"\s*:\s*")[^"]*(")',
    re.IGNORECASE,
)


def sanitize_text(text: Any, secrets: Optional[Sequence[Optional[str]]] = None) -> str:
    """
    对日志或异常文本进行脱敏处理，隐藏令牌、密钥与系统 API Token。
    """
    if text is None:
        return ""
    result = str(text)

    candidate_secrets: List[str] = []
    api_token = getattr(settings, "API_TOKEN", None)
    if api_token:
        candidate_secrets.append(str(api_token))
    if secrets:
        for secret in secrets:
            if secret:
                candidate_secrets.append(str(secret))

    for secret in sorted(set(candidate_secrets), key=len, reverse=True):
        if len(secret) >= 4:
            result = result.replace(secret, "***")

    result = _BEARER_RE.sub(r"\1***", result)
    result = _TOKEN_JSON_RE.sub(r"\1***\2", result)
    result = _TRAKT_KEY_HEADER_RE.sub(r"\1***\2", result)
    result = _TOKEN_PARAM_RE.sub(r"\1***", result)
    return result


def mask_secret_preview(value: Optional[str]) -> str:
    """生成不可逆的密钥预览文本，仅供状态展示。"""
    if not value:
        return ""
    text = str(value).strip()
    if len(text) <= 8:
        return "***"
    return f"{text[:4]}...{text[-4:]}"


def get_tmdb_media_type(mtype: Any) -> Optional[str]:
    """
    将媒体类型映射为 TMDB URL 路径片段（仅允许 "movie" 或 "tv"）。
    """
    if mtype is None:
        return None
    if mtype == MediaType.MOVIE:
        return "movie"
    if mtype == MediaType.TV:
        return "tv"

    raw = mtype.value if hasattr(mtype, "value") else str(mtype)
    normalized = raw.strip().lower()
    if normalized in {"movie", "movies", "电影"}:
        return "movie"
    if normalized in {"tv", "show", "shows", "season", "seasons", "电视剧", "剧集"}:
        return "tv"
    return None


def media_source_to_str(media_source: Any) -> str:
    """将 MediaSource 枚举或字符串规范为小写字符串。"""
    if media_source is None:
        return ""
    normalized = normalize_media_source(media_source)
    if normalized is not None:
        return normalized.value if hasattr(normalized, "value") else str(normalized).lower()
    raw = media_source.value if hasattr(media_source, "value") else str(media_source)
    return raw.strip().lower()


def build_tmdb_url(media_source: Any, media_id: Any, mtype: Any) -> str:
    """
    构造安全的 TMDB 详情页 URL（https://www.themoviedb.org/{movie|tv}/{id}）。
    非 TMDB 来源或缺失 ID/类型时返回空字符串。
    """
    if media_id in (None, ""):
        return ""
    source_str = media_source_to_str(media_source)
    if source_str not in {"tmdb", ""}:
        return ""
    if source_str == "" and not str(media_id).isdigit():
        return ""
    tmdb_type = get_tmdb_media_type(mtype)
    if not tmdb_type:
        return ""
    return f"https://www.themoviedb.org/{tmdb_type}/{str(media_id).strip()}"


def parse_list_config(config: str) -> Tuple[Optional[str], Optional[str]]:
    """
    解析 Trakt 自定义列表配置，支持 `username/list_id` 或完整 Trakt 列表 URL。
    """
    if not config or not isinstance(config, str):
        return None, None
    cleaned = config.strip()
    if not cleaned:
        return None, None

    if cleaned.startswith(("http://", "https://")):
        parsed = urlparse(cleaned)
        parts = [p for p in parsed.path.split("/") if p]
        if "users" in parts and "lists" in parts:
            users_idx = parts.index("users")
            lists_idx = parts.index("lists")
            if users_idx + 1 < len(parts) and lists_idx + 1 < len(parts):
                username = parts[users_idx + 1].strip()
                list_id = parts[lists_idx + 1].strip()
                if username and list_id:
                    return username, list_id
        return None, None

    cleaned_no_query = cleaned.split("?")[0].split("#")[0].strip("/")
    parts = [p.strip() for p in cleaned_no_query.split("/") if p.strip()]
    if len(parts) == 2:
        return parts[0], parts[1]
    return None, None


def normalize_custom_lists(raw: Any) -> List[str]:
    """将逗号/换行分隔的字符串或列表规范化为去重后的自定义列表数组。"""
    if not raw:
        return []
    candidates: List[str] = []
    if isinstance(raw, str):
        for chunk in re.split(r"[,\n\r]+", raw):
            item = chunk.strip()
            if item:
                candidates.append(item)
    elif isinstance(raw, (list, tuple, set)):
        for elem in raw:
            item = str(elem).strip()
            if item:
                candidates.append(item)

    deduped: List[str] = []
    seen = set()
    for item in candidates:
        if item not in seen:
            seen.add(item)
            deduped.append(item)
    return deduped


def serialize_custom_lists(raw: Any) -> str:
    """将自定义列表规范化后序列化为逗号分隔字符串。"""
    return ",".join(normalize_custom_lists(raw))


# ── Pydantic API 数据模型 ──────────────────────────────────────────

class HistoryStats(BaseModel):
    total: int = 0
    movies: int = 0
    shows: int = 0
    seasons: int = 0
    watchlist: int = 0
    custom_lists: int = 0


class HistoryItem(BaseModel):
    action: str = "subscribe"
    title: str = ""
    type: str = "电影"
    year: Optional[str] = None
    season: Optional[int] = None
    is_season: bool = False
    poster: Optional[str] = None
    overview: Optional[str] = None
    media_source: str = "tmdb"
    media_id: str = ""
    tmdbid: Optional[Any] = None
    tmdb_url: str = ""
    source: str = "watchlist"
    time: str = ""


class HistoryListData(BaseModel):
    items: List[HistoryItem] = Field(default_factory=list)
    total: int = 0
    page: int = 1
    page_size: int = 20
    total_pages: int = 1
    sources: List[str] = Field(default_factory=list)
    stats: HistoryStats = Field(default_factory=HistoryStats)


class HistoryDeleteRequest(BaseModel):
    media_source: Optional[str] = None
    media_id: Optional[str] = None
    tmdbid: Optional[str] = None
    season: Optional[int] = None
    delete_subscribe: bool = False


class HistoryDeleteData(BaseModel):
    deleted_history: int = 0
    deleted_subscribes: int = 0
    delete_subscribe: bool = False


class TraktStatusData(BaseModel):
    enabled: bool = False
    auth_mode: str = AUTH_MODE_PUBLIC
    authenticated: bool = False
    auth_status: str = "unconfigured"
    trakt_username: str = ""
    username_verified: bool = False
    has_client_id: bool = False
    has_client_secret: bool = False
    has_refresh_token: bool = False
    client_id_preview: str = ""
    token_expires_at: Optional[str] = None
    token_remaining_seconds: Optional[int] = None
    last_sync_time: str = ""
    cron: str = DEFAULT_CRON
    sync_type: str = "all"
    add_and_enable: bool = True
    notify: bool = True
    use_proxy: bool = False
    enable_sidebar_nav: bool = False
    custom_lists: List[str] = Field(default_factory=list)
    stats: HistoryStats = Field(default_factory=HistoryStats)


class VerifyPublicRequest(BaseModel):
    client_id: Optional[str] = None
    trakt_username: Optional[str] = None
    use_proxy: Optional[bool] = None


class VerifyPublicData(BaseModel):
    accessible: bool = False
    username: str = ""
    name: Optional[str] = None
    is_private: bool = False
    is_vip: bool = False
    avatar: Optional[str] = None
    watchlist_count: Optional[int] = None


class DeviceCodeRequest(BaseModel):
    client_id: Optional[str] = None
    client_secret: Optional[str] = None
    use_proxy: Optional[bool] = None


class DeviceCodeData(BaseModel):
    device_code: str
    user_code: str
    verification_url: str = TRAKT_ACTIVATE_URL
    expires_in: int = 600
    interval: int = 5


class DevicePollRequest(BaseModel):
    device_code: str
    client_id: Optional[str] = None
    client_secret: Optional[str] = None
    use_proxy: Optional[bool] = None


class DevicePollData(BaseModel):
    status: str
    interval: Optional[int] = None
    token_expires_at: Optional[str] = None
    token_expires_in: Optional[int] = None
    username: Optional[str] = None


class DeviceDisconnectData(BaseModel):
    disconnected: bool = True


class SyncTriggerRequest(BaseModel):
    scope: str = "all"


class SyncResultData(BaseModel):
    scope: str = "all"
    movies_added: int = 0
    shows_added: int = 0
    movies_exists: int = 0
    shows_exists: int = 0
    errors: int = 0
    last_sync_time: str = ""
