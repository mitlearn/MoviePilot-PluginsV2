# -*- coding: utf-8 -*-
"""
Secure XML parsing, filtering, sanitization, and domain helpers for JackettIndexer.
"""

import re
import xml.etree.ElementTree as ET
from email.utils import parsedate_to_datetime
from typing import Any, Dict, List, Optional, Tuple
from urllib.parse import quote_plus, urlencode

from app.schemas.types import MediaType
from app.sdk.config import settings
from app.sdk.logging import logger
from app.sdk.media import TorrentInfo

DOMAIN_PREFIX = "jackett_indexer."
JACKETT_DOMAIN = "jackett_indexer.claude"
TORZNAB_NS = "http://torznab.com/schemas/2015/feed"
MAX_XML_BYTES = 10 * 1024 * 1024  # 10 MB security cap
VALID_PRIVACIES = frozenset({"private", "semi-public", "semiprivate"})
_UNSAFE_XML_PATTERN = re.compile(r"<!\s*(?:DOCTYPE|ENTITY)\b", re.IGNORECASE)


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


def sanitize_params(params: Optional[Dict[str, Any]]) -> Dict[str, Any]:
    """Mask apikey in parameter dictionaries before logging."""
    if not isinstance(params, dict):
        return {}
    return {
        k: ("***" if str(k).lower() in {"apikey", "api_key", "x-api-key"} else v)
        for k, v in params.items()
    }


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


def extract_indexer_id(site_or_domain: Any) -> Optional[str]:
    """
    Deterministically extract Jackett indexer ID via removeprefix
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
            if suffix:
                return suffix

    fallback_id = get_site_attr(site_or_domain, "indexer_id")
    if fallback_id is not None:
        text = str(fallback_id).strip()
        if text:
            return text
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


def _local_tag(tag: str) -> str:
    """Strip XML namespace or prefix from an ElementTree tag."""
    if "}" in tag:
        tag = tag.rsplit("}", 1)[1]
    if ":" in tag:
        tag = tag.rsplit(":", 1)[1]
    return tag


def safe_parse_xml(xml_content: str) -> ET.Element:
    """
    Safely parse XML via ElementTree while enforcing size limits and rejecting
    DOCTYPE / ENTITY declarations to prevent XXE/billion-laughs attacks.
    """
    if not xml_content or not isinstance(xml_content, str):
        raise ValueError("Empty or non-string XML payload")
    if len(xml_content) > MAX_XML_BYTES or len(xml_content.encode("utf-8", errors="ignore")) > MAX_XML_BYTES:
        raise ValueError(f"XML payload exceeds {MAX_XML_BYTES} bytes limit")
    if _UNSAFE_XML_PATTERN.search(xml_content):
        raise ValueError("Unsafe XML DTD/ENTITY declaration rejected")
    return ET.fromstring(xml_content)


def _child_text(parent: ET.Element, name: str, default: str = "") -> str:
    for child in parent:
        if _local_tag(child.tag) == name:
            return (child.text or "").strip()
    return default


def _format_jackett_error_elem(root: ET.Element) -> Optional[str]:
    if _local_tag(root.tag) != "error":
        return None
    error_code = root.attrib.get("code", "")
    error_desc = root.attrib.get("description", "")
    if not error_desc:
        return f"Error code {error_code}" if error_code else "Unknown Torznab error"

    first_line = error_desc.split("\n", 1)[0].strip()
    if "Exception" in first_line and ":" in first_line:
        parts = first_line.split(":")
        if len(parts) >= 3:
            return sanitize_url(":".join(parts[-2:]).strip())
        if len(parts) >= 2:
            return sanitize_url(parts[-1].strip())
    return sanitize_url(first_line)


def parse_jackett_error(xml_content: str) -> Optional[str]:
    """Parse Jackett Torznab <error> XML payload into a sanitized message."""
    if not xml_content or "<error" not in xml_content:
        return None
    try:
        root = safe_parse_xml(xml_content)
        return _format_jackett_error_elem(root)
    except Exception:
        return None


def parse_categories_from_element(
    root: ET.Element,
    music_enable: Optional[bool] = None,
) -> Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]:
    """
    Parse Torznab <category>/<subcat> elements into MoviePilot category dict.

    Returns:
        (category_map_or_none, is_xxx_only, is_music_only_filtered)
    """
    cat_elements = [
        elem
        for elem in root.iter()
        if _local_tag(elem.tag) in ("category", "subcat")
    ]
    if not cat_elements:
        return None, False, False

    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    category_map: Dict[str, List[Dict[str, Any]]] = {
        "movie": [],
        "tv": [],
        "music": [],
    }
    seen_ids: Dict[str, set[int]] = {"movie": set(), "tv": set(), "music": set()}
    top_level_categories: set[int] = set()

    for elem in cat_elements:
        cat_id = elem.attrib.get("id", "")
        cat_name = elem.attrib.get("name", "")
        if not cat_id:
            continue
        try:
            cat_num = int(cat_id)
        except (ValueError, TypeError):
            continue

        top_level = (cat_num // 1000) * 1000
        top_level_categories.add(top_level)
        cat_entry = {
            "id": cat_num,
            "cat": cat_name or f"Category {cat_num}",
            "desc": cat_name or f"Category {cat_num}",
        }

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


def parse_caps_xml(
    xml_content: str,
    music_enable: Optional[bool] = None,
) -> Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool]:
    """Parse Jackett t=caps XML response securely."""
    try:
        root = safe_parse_xml(xml_content)
        err = _format_jackett_error_elem(root)
        if err:
            return None, False, False
        return parse_categories_from_element(root, music_enable=music_enable)
    except Exception:
        return None, False, False


def parse_indexers_xml(
    xml_content: str,
    plugin_name: str = "Jackett索引器",
) -> Tuple[List[Dict[str, Any]], Optional[str]]:
    """
    Parse Jackett t=indexers XML response securely.

    Returns:
        (indexers_list, error_message_or_none)
    """
    try:
        root = safe_parse_xml(xml_content)
        err = _format_jackett_error_elem(root)
        if err:
            logger.error(f"【{plugin_name}】Torznab错误：{err}")
            return [], err

        indexers: List[Dict[str, Any]] = []
        for elem in root.iter():
            if _local_tag(elem.tag) != "indexer":
                continue
            idx_id = elem.attrib.get("id", "").strip()
            title = _child_text(elem, "title", default="")
            if not idx_id or not title:
                continue

            inline_caps_elem = None
            for child in elem:
                if _local_tag(child.tag) == "caps":
                    inline_caps_elem = child
                    break

            indexers.append(
                {
                    "id": idx_id,
                    "title": title,
                    "type": elem.attrib.get("type", "").strip(),
                    "language": elem.attrib.get("language", "en-US") or "en-US",
                    "_inline_caps": inline_caps_elem,
                }
            )
        return indexers, None
    except Exception as exc:
        err_msg = sanitize_url(exc)
        logger.error(f"【{plugin_name}】解析索引器XML失败：{err_msg}")
        return [], err_msg


def build_rss_url(
    host: str,
    api_key: str,
    indexer_name: str,
    category: Optional[Dict[str, List[Dict[str, Any]]]] = None,
    music_enable: Optional[bool] = None,
) -> str:
    """Build Jackett Torznab RSS URL for an indexer (never expose in public DOM)."""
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
        ("apikey", api_key),
        ("t", "rss"),
        ("cat", ",".join(cat_ids)),
        ("limit", 30),
    ]
    return (
        f"{host.rstrip('/')}/api/v2.0/indexers/{indexer_name}/results/torznab/api"
        f"?{urlencode(params)}"
    )


def build_indexer_dict(
    indexer: Dict[str, Any],
    caps_result: Tuple[Optional[Dict[str, List[Dict[str, Any]]]], bool, bool],
    host: str,
    plugin_name: str,
) -> Tuple[Optional[Dict[str, Any]], str]:
    """
    Build sanitized MoviePilot indexer dict without 'search' key or raw credentials.

    Returns:
        (indexer_dict_or_none, skip_reason)
    """
    indexer_id = str(indexer.get("id") or "").strip()
    if not indexer_id:
        return None, "invalid"
    indexer_title = str(indexer.get("title") or indexer_id)
    raw_type = str(indexer.get("type") or "").strip()
    privacy = raw_type if raw_type else "private"

    if privacy.lower() not in VALID_PRIVACIES:
        return None, "public"

    category, is_xxx_only, is_music_only = caps_result
    if is_xxx_only:
        return None, "xxx"
    if is_music_only:
        return None, "music"
    if not category:
        return None, "empty_category"

    domain = f"{DOMAIN_PREFIX}{indexer_id}"
    indexer_dict: Dict[str, Any] = {
        "id": f"{plugin_name}-{indexer_title}",
        "name": f"{plugin_name}-{indexer_title}",
        "url": f"{host.rstrip('/')}/api/v2.0/indexers/{indexer_id}/results/torznab/",
        "domain": domain,
        "indexer_id": indexer_id,
        "language": "en",
        "public": False,
        "privacy": privacy,
        "proxy": False,
        "category": category,
    }
    return indexer_dict, ""


def _parse_rfc2822_date(date_str: str) -> str:
    try:
        if not date_str:
            return ""
        dt = parsedate_to_datetime(date_str)
        return dt.strftime("%Y-%m-%d %H:%M:%S")
    except Exception:
        return str(date_str or "")


def _get_torznab_attrs(item: ET.Element) -> Dict[str, List[str]]:
    attrs: Dict[str, List[str]] = {}
    for elem in item:
        if _local_tag(elem.tag) == "attr":
            name = elem.attrib.get("name", "").strip().lower()
            val = elem.attrib.get("value", "")
            if name:
                attrs.setdefault(name, []).append(val)
    return attrs


def _attr_first(attrs: Dict[str, List[str]], name: str, default: str = "") -> str:
    vals = attrs.get(name.lower())
    return vals[0] if vals else default


def _attr_int(attrs: Dict[str, List[str]], name: str, default: int = 0) -> int:
    val = _attr_first(attrs, name, "")
    try:
        return int(val) if val.strip().lstrip("-").isdigit() else default
    except (ValueError, TypeError):
        return default


def _attr_float(attrs: Dict[str, List[str]], name: str, default: float = 0.0) -> float:
    val = _attr_first(attrs, name, "")
    try:
        return float(val) if val else default
    except (ValueError, TypeError):
        return default


def _torznab_category_label(
    attrs: Dict[str, List[str]],
    music_enable: Optional[bool] = None,
) -> Optional[str]:
    music_on = is_music_enabled() if music_enable is None else bool(music_enable)
    for raw_cat in attrs.get("category", []):
        try:
            cat_num = int(raw_cat)
        except (ValueError, TypeError):
            continue
        top_level = (cat_num // 1000) * 1000
        if top_level == 2000:
            return "movie"
        if top_level == 5000:
            return "tv"
        if top_level == 3000 and music_on:
            return "music"
    return None


def parse_torznab_xml(
    xml_content: str,
    site_name: str,
    plugin_name: str = "Jackett索引器",
    site_id: Optional[int] = None,
    site_order: int = 0,
    site_proxy: bool = False,
    site_downloader: Optional[str] = None,
    music_enable: Optional[bool] = None,
) -> List[TorrentInfo]:
    """Parse Jackett Torznab RSS/search XML securely via ElementTree."""
    results: List[TorrentInfo] = []
    try:
        root = safe_parse_xml(xml_content)
        err = _format_jackett_error_elem(root)
        if err:
            logger.error(f"【{plugin_name}】Torznab错误：{err}")
            return results

        channel = None
        for elem in root.iter():
            if _local_tag(elem.tag) == "channel":
                channel = elem
                break
        if channel is None:
            return results

        for item in channel:
            if _local_tag(item.tag) != "item":
                continue
            try:
                title = _child_text(item, "title", default="")
                if not title:
                    continue

                attrs = _get_torznab_attrs(item)

                enclosure = ""
                for child in item:
                    if _local_tag(child.tag) == "enclosure":
                        enclosure = child.attrib.get("url", "").strip()
                        if enclosure:
                            break
                if not enclosure:
                    enclosure = _child_text(item, "link", default="")
                magnet_url = _attr_first(attrs, "magneturl", "")
                if magnet_url:
                    enclosure = magnet_url
                if not enclosure:
                    continue

                size_str = _child_text(item, "size", default="") or _attr_first(attrs, "size", "0")
                size = int(size_str) if size_str.isdigit() else 0

                seeders = _attr_int(attrs, "seeders", 0)
                if "peers" in attrs:
                    peers = _attr_int(attrs, "peers", 0)
                    leechers = max(0, peers - seeders)
                else:
                    leechers = _attr_int(attrs, "leechers", 0)

                pub_date = _child_text(item, "pubDate", default="")
                description = _child_text(item, "description", default="")
                page_url = _child_text(item, "comments", default="") or _child_text(
                    item, "guid", default=""
                )
                imdb_id = _attr_first(attrs, "imdbid", "")
                grabs = _attr_int(attrs, "grabs", 0)
                download_factor = _attr_float(attrs, "downloadvolumefactor", 1.0)
                upload_factor = _attr_float(attrs, "uploadvolumefactor", 1.0)
                cat_label = _torznab_category_label(attrs, music_enable=music_enable)

                results.append(
                    TorrentInfo(
                        site=site_id,
                        site_name=site_name,
                        site_order=site_order,
                        site_proxy=site_proxy,
                        site_downloader=site_downloader,
                        title=title,
                        enclosure=enclosure,
                        description=description,
                        size=size,
                        seeders=seeders,
                        peers=leechers,
                        page_url=page_url,
                        pubdate=_parse_rfc2822_date(pub_date),
                        imdbid=format_imdb_id(imdb_id),
                        downloadvolumefactor=download_factor,
                        uploadvolumefactor=upload_factor,
                        category=cat_label,
                        grabs=grabs,
                    )
                )
            except Exception as exc:
                logger.warning(f"【{plugin_name}】解析Torznab item失败：{sanitize_url(exc)}")
                continue
    except Exception as exc:
        logger.error(f"【{plugin_name}】解析Torznab XML异常：{sanitize_url(exc)}")
    return results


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
