# -*- coding: utf-8 -*-
"""
Parsing, filtering, sanitization, and domain helpers for ProwlarrIndexer.
"""

import re
from datetime import datetime
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import quote_plus, urlencode

from app.schemas.types import MediaType
from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.media import TorrentInfo

DOMAIN_PREFIX = "prowlarr_indexer."
PROWLARR_DOMAIN = "prowlarr_indexer.claude"
VALID_PRIVACIES = frozenset({"private", "semiprivate"})


def is_music_enabled() -> bool:
    """Dynamically read system MUSIC_ENABLE setting."""
    return bool(getattr(settings, "MUSIC_ENABLE", False))


def sanitize_url(text: Any, secret: str = "") -> str:
    """Mask apikey/api_key/X-Api-Key and optional raw secret from logs and errors."""
    if text is None:
        return ""
    value = str(text)
    if not value:
        return ""
    value = re.sub(
        r"(?i)([?&](?:apikey|api_key|x-api-key)=)([^&\s\"']+)",
        r"\1***",
        value,
    )
    value = re.sub(
        r"(?i)(['\"]?(?:apikey|api_key|x-api-key)['\"]?\s*[:=]\s*['\"]?)([^'\"\s,;}\]]+)",
        r"\1***",
        value,
    )
    value = re.sub(
        r"(https?://)([^:@\s/]+):([^@\s/]+)@",
        r"\1***:***@",
        value,
    )
    if secret and len(secret.strip()) >= 4:
        stripped = secret.strip()
        value = value.replace(stripped, "***")
        encoded = quote_plus(stripped)
        if encoded and encoded != stripped:
            value = value.replace(encoded, "***")
    return value


def sanitize_config(config: Optional[Dict[str, Any]]) -> Dict[str, Any]:
    """Return a copy of plugin configuration with secrets masked for logging."""
    if not isinstance(config, dict):
        return {}
    masked = dict(config)
    if masked.get("api_key"):
        masked["api_key"] = "***"
    return masked


def normalize_domain(raw: Any) -> str:
    """Strip URL scheme, path, query, fragment, and trailing slashes from a domain."""
    if not raw:
        return ""
    text = str(raw).strip()
    if "://" in text:
        text = text.split("://", 1)[1]
    text = text.split("/", 1)[0].split("?", 1)[0].split("#", 1)[0]
    return text.strip().rstrip("/")


def get_site_attr(site: Any, key: str, default: Any = None) -> Any:
    """Read attribute or mapping value uniformly from Site ORM model or dict."""
    if site is None:
        return default
    if isinstance(site, dict):
        return site.get(key, default)
    return getattr(site, key, default)


def extract_indexer_id(site_or_domain: Any) -> Optional[int]:
    """
    Deterministically extract numeric Prowlarr indexer ID via removeprefix
    with indexer_id fallback (never split('.')[-1]).
    """
    if site_or_domain is None:
        return None

    candidates: List[Any] = []
    if isinstance(site_or_domain, str):
        candidates.append(site_or_domain)
    else:
        candidates.append(get_site_attr(site_or_domain, "domain"))
        candidates.append(get_site_attr(site_or_domain, "url"))

    for raw in candidates:
        cleaned = normalize_domain(raw)
        if not cleaned:
            continue
        if cleaned.lower().startswith(DOMAIN_PREFIX):
            suffix = cleaned[len(DOMAIN_PREFIX) :]
            if suffix.isdigit():
                return int(suffix)

    fallback_id = get_site_attr(site_or_domain, "indexer_id")
    if fallback_id is not None:
        fallback_str = str(fallback_id).strip()
        if fallback_str.isdigit():
            return int(fallback_str)
    return None


def is_imdb_id(keyword: str) -> bool:
    """Check whether keyword matches IMDb ID format (tt followed by 7+ digits)."""
    if not keyword:
        return False
    return bool(re.match(r"^tt\d{7,}$", keyword.strip()))


def is_english_keyword(keyword: str) -> bool:
    """Check whether keyword is primarily ASCII/English rather than CJK."""
    if not keyword:
        return False
    cleaned = re.sub(r"[.,!?;:()\[\]{}\s\-_]+", "", keyword)
    if not cleaned:
        return True
    total_count = len(cleaned)
    ascii_count = sum(1 for ch in cleaned if ord(ch) < 128)
    cjk_count = sum(
        1
        for ch in cleaned
        if "\u4e00" <= ch <= "\u9fff"
        or "\u3040" <= ch <= "\u309f"
        or "\u30a0" <= ch <= "\u30ff"
        or "\uac00" <= ch <= "\ud7af"
    )
    if cjk_count > 0 and (cjk_count / total_count) > 0.3:
        return False
    return (ascii_count / total_count) > 0.5


def format_imdb_id(imdb_id: Any) -> str:
    """Normalize IMDb ID to 'tt' prefixed format."""
    if not imdb_id:
        return ""
    imdb_str = str(imdb_id).strip()
    if not imdb_str:
        return ""
    if not imdb_str.startswith("tt"):
        imdb_str = f"tt{imdb_str}"
    return imdb_str


def get_search_categories(
    mtype: Optional[MediaType] = None,
    music_enable: Optional[bool] = None,
) -> List[int]:
    """Resolve Torznab top-level category IDs based on media type and MUSIC_ENABLE."""
    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    if mtype == MediaType.MOVIE:
        return [2000]
    if mtype == MediaType.TV:
        return [5000]
    if mtype == MediaType.MUSIC:
        return [3000] if music_on else []
    return [2000, 5000, 3000] if music_on else [2000, 5000]


def indexer_supports_media_type(
    indexer: Dict[str, Any],
    mtype: Optional[MediaType],
    music_enable: Optional[bool] = None,
) -> bool:
    """Check whether an indexer's category map supports the requested media type."""
    if mtype is None:
        return True
    category = indexer.get("category") or {}
    if not isinstance(category, dict) or not category:
        return True
    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    if mtype == MediaType.MOVIE:
        return bool(category.get("movie"))
    if mtype == MediaType.TV:
        return bool(category.get("tv"))
    if mtype == MediaType.MUSIC:
        return bool(music_on and category.get("music"))
    return True


def _iter_raw_categories(capabilities: Dict[str, Any]) -> List[Dict[str, Any]]:
    """Flatten top-level and nested subCategories from Prowlarr capabilities."""
    raw_cats = capabilities.get("categories") or []
    items: List[Dict[str, Any]] = []
    for cat in raw_cats:
        if not isinstance(cat, dict):
            continue
        items.append(cat)
        for sub in cat.get("subCategories") or []:
            if isinstance(sub, dict):
                items.append(sub)
    return items


def extract_indexer_categories(
    indexer_detail: Optional[Dict[str, Any]],
    music_enable: Optional[bool] = None,
) -> Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]:
    """
    Convert Prowlarr capabilities into MoviePilot category dictionary.

    Returns:
        (category_map_or_none, is_xxx_only, is_music_only_filtered)
    """
    if not isinstance(indexer_detail, dict):
        return None, False, False

    capabilities = indexer_detail.get("capabilities") or {}
    if not isinstance(capabilities, dict) or not capabilities:
        return None, False, False

    categories = _iter_raw_categories(capabilities)
    if not categories:
        return None, False, False

    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    category_map: Dict[str, List[Dict[str, Any]]] = {
        "movie": [],
        "tv": [],
        "music": [],
    }
    seen_ids: Dict[str, set[int]] = {"movie": set(), "tv": set(), "music": set()}
    top_level_categories: set[int] = set()

    for cat in categories:
        cat_id = cat.get("id")
        cat_name = str(cat.get("name") or "")
        if cat_id is None:
            continue
        try:
            cat_num = int(cat_id)
        except (ValueError, TypeError):
            continue

        top_level = (cat_num // 1000) * 1000
        top_level_categories.add(top_level)
        cat_entry = {"id": cat_num, "cat": cat_name, "desc": cat_name}

        if top_level == 2000 and cat_num not in seen_ids["movie"]:
            seen_ids["movie"].add(cat_num)
            category_map["movie"].append(cat_entry)
        elif top_level == 5000 and cat_num not in seen_ids["tv"]:
            seen_ids["tv"].add(cat_num)
            category_map["tv"].append(cat_entry)
        elif top_level == 3000 and music_on and cat_num not in seen_ids["music"]:
            seen_ids["music"].add(cat_num)
            category_map["music"].append(cat_entry)

    has_xxx = 6000 in top_level_categories
    has_other_content = any(c != 6000 for c in top_level_categories)
    is_xxx_only = has_xxx and not has_other_content
    if is_xxx_only:
        return None, True, False

    is_music_only_filtered = (
        not music_on
        and 3000 in top_level_categories
        and not category_map["movie"]
        and not category_map["tv"]
    )
    if is_music_only_filtered:
        return None, False, True

    result: Dict[str, List[Dict[str, Any]]] = {}
    for key in ("movie", "tv", "music"):
        if category_map[key]:
            result[key] = category_map[key]

    return (result if result else None), False, False


def build_rss_url(
    host: str,
    api_key: str,
    indexer_id: int,
    category: Optional[Dict[str, List[Dict[str, Any]]]] = None,
    music_enable: Optional[bool] = None,
) -> str:
    """Build Prowlarr Newznab RSS URL for an indexer (never expose in public DOM)."""
    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    cat_ids: List[str] = []
    if category:
        if category.get("movie"):
            cat_ids.append("2000")
        if category.get("tv"):
            cat_ids.append("5000")
        if music_on and category.get("music"):
            cat_ids.append("3000")
    if not cat_ids:
        cat_ids = ["2000", "5000", "3000"] if music_on else ["2000", "5000"]

    params = [
        ("t", "search"),
        ("apikey", api_key),
        ("q", ""),
        ("cat", ",".join(cat_ids)),
        ("limit", 30),
    ]
    return f"{host.rstrip('/')}/api/v1/indexer/{indexer_id}/newznab?{urlencode(params)}"


def build_indexer_dict(
    indexer: Dict[str, Any],
    detail: Optional[Dict[str, Any]],
    host: str,
    plugin_name: str,
    music_enable: Optional[bool] = None,
) -> Tuple[Optional[Dict[str, Any]], str]:
    """
    Build sanitized MoviePilot indexer dict without 'search' key or raw credentials.

    Returns:
        (indexer_dict_or_none, skip_reason) where skip_reason is "" if kept,
        or one of "public", "xxx", "music", "empty_category", "invalid".
    """
    indexer_id = indexer.get("id")
    if indexer_id is None or not str(indexer_id).strip().isdigit():
        return None, "invalid"
    indexer_id_int = int(indexer_id)
    indexer_title = str(indexer.get("name") or indexer_id_int)

    privacy = str(indexer.get("privacy") or "private")
    if privacy.lower() not in VALID_PRIVACIES:
        return None, "public"

    detail_source = detail if isinstance(detail, dict) else indexer
    category, is_xxx_only, is_music_only = extract_indexer_categories(
        detail_source,
        music_enable=music_enable,
    )
    if is_xxx_only:
        return None, "xxx"
    if is_music_only:
        return None, "music"
    if not category:
        return None, "empty_category"

    domain = f"{DOMAIN_PREFIX}{indexer_id_int}"
    indexer_dict: Dict[str, Any] = {
        "id": f"{plugin_name}-{indexer_title}",
        "name": f"{plugin_name}-{indexer_title}",
        "url": f"{host.rstrip('/')}/api/v1/indexer/{indexer_id_int}",
        "domain": domain,
        "indexer_id": str(indexer_id_int),
        "language": "en",
        "public": False,
        "privacy": privacy,
        "proxy": False,
        "category": category,
    }
    return indexer_dict, ""


def torrent_category(
    categories: Any,
    music_enable: Optional[bool] = None,
) -> Optional[str]:
    """Map Prowlarr Torznab category IDs to MoviePilot media category string."""
    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    for category in categories or []:
        try:
            category_id = int(
                category.get("id") if isinstance(category, dict) else category
            )
        except (TypeError, ValueError):
            continue
        top_level = (category_id // 1000) * 1000
        if top_level == 2000:
            return "movie"
        if top_level == 5000:
            return "tv"
        if top_level == 3000 and music_on:
            return "music"
    return None


def parse_publish_date(date_str: str) -> str:
    """Parse ISO 8601 date string into 'YYYY-MM-DD HH:MM:SS'."""
    try:
        if not date_str:
            return ""
        dt = datetime.fromisoformat(str(date_str).replace("Z", "+00:00"))
        return dt.strftime("%Y-%m-%d %H:%M:%S")
    except Exception:
        return str(date_str or "")


def parse_prowlarr_error(error_data: Any) -> Optional[str]:
    """Extract sanitized error message from Prowlarr error JSON."""
    if not isinstance(error_data, dict):
        return None
    message = error_data.get("message") or error_data.get("error") or ""
    if not message:
        return None
    return sanitize_url(str(message).strip())


def parse_torrent_info(
    item: Dict[str, Any],
    site_name: str,
    plugin_name: str = "Prowlarr索引器",
    site_id: Optional[int] = None,
    site_order: int = 0,
    site_proxy: bool = False,
    site_downloader: Optional[str] = None,
    music_enable: Optional[bool] = None,
) -> Optional[TorrentInfo]:
    """Parse a single Prowlarr search JSON item into TorrentInfo."""
    try:
        if not isinstance(item, dict):
            return None

        title = str(item.get("title") or "").strip()
        if not title:
            return None

        download_url = str(item.get("downloadUrl") or "")
        magnet_url = str(item.get("magnetUrl") or "")
        enclosure = download_url or magnet_url
        if not enclosure:
            return None

        indexer_flags = item.get("indexerFlags", [])
        download_volume_factor = 1.0
        upload_volume_factor = 1.0

        if isinstance(indexer_flags, list) and indexer_flags:
            flags_lower = [str(flag).lower() for flag in indexer_flags]
            freeleech_flags = {
                "g_freeleech",
                "freeleech",
                "g_personalfreeleech",
                "personalfreeleech",
            }
            halfleech_flags = {"g_halfleech", "halfleech"}
            doubleupload_flags = {"g_doubleupload", "doubleupload"}

            if any(flag in freeleech_flags for flag in flags_lower):
                download_volume_factor = 0.0
            elif any(flag in halfleech_flags for flag in flags_lower):
                download_volume_factor = 0.5

            if any(flag in doubleupload_flags for flag in flags_lower):
                upload_volume_factor = 2.0
        elif isinstance(indexer_flags, int):
            if (indexer_flags & 1) or (indexer_flags & 32):
                download_volume_factor = 0.0
            elif indexer_flags & 4:
                download_volume_factor = 0.5
            if indexer_flags & 8:
                upload_volume_factor = 2.0

        return TorrentInfo(
            site=site_id,
            site_name=site_name,
            site_order=site_order,
            site_proxy=site_proxy,
            site_downloader=site_downloader,
            title=title,
            enclosure=enclosure,
            description=str(item.get("sortTitle") or ""),
            size=int(item.get("size") or 0),
            seeders=int(item.get("seeders") or 0),
            peers=int(item.get("leechers") or 0),
            page_url=str(item.get("infoUrl") or item.get("guid") or ""),
            pubdate=parse_publish_date(str(item.get("publishDate") or "")),
            imdbid=format_imdb_id(item.get("imdbId")),
            downloadvolumefactor=download_volume_factor,
            uploadvolumefactor=upload_volume_factor,
            category=torrent_category(item.get("categories"), music_enable=music_enable),
            grabs=int(item.get("grabs") or 0),
        )
    except Exception as exc:
        logger.error(f"【{plugin_name}】解析种子信息异常：{sanitize_url(exc)}")
        return None


def torrent_to_dict(torrent: TorrentInfo) -> Dict[str, Any]:
    """Serialize TorrentInfo object into plain API dictionary."""
    imdb_val = getattr(torrent, "imdbid", "") or ""
    if not imdb_val and getattr(torrent, "media_source", None):
        media_id = getattr(torrent, "media_id", "") or ""
        if str(media_id).startswith("tt"):
            imdb_val = str(media_id)
    return {
        "title": torrent.title or "",
        "description": torrent.description or "",
        "enclosure": torrent.enclosure or "",
        "page_url": torrent.page_url or "",
        "size": int(torrent.size or 0),
        "seeders": int(torrent.seeders or 0),
        "peers": int(torrent.peers or 0),
        "pubdate": torrent.pubdate or "",
        "imdbid": imdb_val,
        "downloadvolumefactor": float(
            torrent.downloadvolumefactor
            if torrent.downloadvolumefactor is not None
            else 1.0
        ),
        "uploadvolumefactor": float(
            torrent.uploadvolumefactor
            if torrent.uploadvolumefactor is not None
            else 1.0
        ),
        "site_name": torrent.site_name or "",
        "grabs": int(getattr(torrent, "grabs", 0) or 0),
        "category": getattr(torrent, "category", None),
    }
