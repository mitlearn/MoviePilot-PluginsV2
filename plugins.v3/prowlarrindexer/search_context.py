# -*- coding: utf-8 -*-
"""
Thin, idempotent, ref-counted ContextVar bridge on SearchProviderOwner.

Captures {sites, mediainfo, keyword, area, mtype} during V3 sync, async, and
streaming site searches without modifying return values or double-searching.
"""

import inspect
import threading
from contextvars import ContextVar
from dataclasses import dataclass
from typing import Any, Callable, Dict, List, Optional, Set

from app.schemas.types import MediaType
from app.sdk.logging import logger
from app.sdk.utilities import StringUtils

from .parser import is_english_keyword, is_imdb_id


@dataclass(frozen=True)
class SearchContext:
    """Read-only snapshot of active SearchProviderOwner search context."""

    sites: Optional[List[int]] = None
    mediainfo: Any = None
    keyword: Optional[str] = None
    area: Optional[str] = "title"
    mtype: Optional[MediaType] = None

    def get(self, key: str, default: Any = None) -> Any:
        return getattr(self, key, default)

    def to_dict(self) -> Dict[str, Any]:
        return {
            "sites": self.sites,
            "mediainfo": self.mediainfo,
            "keyword": self.keyword,
            "area": self.area,
            "mtype": self.mtype,
        }


_REGISTRY_ATTR = "_mp_ext_indexer_search_ctx_registry_v1"
_PLUGIN_TAG = "prowlarr"


def _get_registry(owner_cls: Any = None) -> Optional[Dict[str, Any]]:
    if owner_cls is None:
        try:
            from app.chain.search.provider import SearchProviderOwner as owner_cls
        except ImportError:
            return None
    reg = getattr(owner_cls, _REGISTRY_ATTR, None)
    if reg is None:
        reg = {
            "lock": threading.RLock(),
            "var": ContextVar("mp_ext_indexer_search_context_v1", default=None),
            "subscribers": set(),
            "orig_sync": None,
            "orig_iter": None,
            "wrapped_sync": None,
            "wrapped_iter": None,
        }
        setattr(owner_cls, _REGISTRY_ATTR, reg)
    return reg


def get_current_search_context() -> Optional[SearchContext]:
    """Return the active SearchContext for the current execution/async task."""
    reg = _get_registry()
    if reg is None:
        return None
    return reg["var"].get()


def _extract_context(
    orig_func: Callable[..., Any],
    chain_self: Any,
    args: tuple[Any, ...],
    kwargs: Dict[str, Any],
) -> SearchContext:
    """Bind call arguments cleanly without mutating them."""
    bound_args: Dict[str, Any] = {}
    try:
        sig = inspect.signature(orig_func)
        bound = sig.bind_partial(chain_self, *args, **kwargs)
        bound_args = dict(bound.arguments)
    except Exception:
        bound_args = dict(kwargs)

    sites_raw = bound_args.get("sites", kwargs.get("sites"))
    sites = list(sites_raw) if isinstance(sites_raw, (list, tuple, set)) else None
    return SearchContext(
        sites=sites,
        mediainfo=bound_args.get("mediainfo", kwargs.get("mediainfo")),
        keyword=bound_args.get("keyword", kwargs.get("keyword")),
        area=bound_args.get("area", kwargs.get("area", "title")),
        mtype=bound_args.get("mtype", kwargs.get("mtype")),
    )


def _reset_token(reg: Dict[str, Any], token: Any) -> None:
    try:
        reg["var"].reset(token)
    except ValueError:
        reg["var"].set(None)


def register_search_context_bridge(
    instance_key: int,
    plugin_name: str = "Prowlarr索引器",
) -> None:
    """
    Register an active plugin instance in the shared SearchProviderOwner registry.
    Cross-plugin safe, clone-safe, and idempotent.
    """
    try:
        from app.chain.search.provider import SearchProviderOwner
    except ImportError:
        logger.warning(f"【{plugin_name}】无法导入 SearchProviderOwner，跳过搜索上下文桥接")
        return

    reg = _get_registry(SearchProviderOwner)
    if reg is None:
        return

    subscriber = (_PLUGIN_TAG, instance_key)
    with reg["lock"]:
        reg["subscribers"].add(subscriber)
        cur_sync = getattr(SearchProviderOwner, "_search_all_sites", None)
        cur_iter = getattr(SearchProviderOwner, "_iter_torrent_events", None)
        if (
            reg["wrapped_sync"] is not None
            and reg["wrapped_iter"] is not None
            and cur_sync is reg["wrapped_sync"]
            and cur_iter is reg["wrapped_iter"]
        ):
            return

        if not callable(cur_sync) or not callable(cur_iter):
            logger.warning(f"【{plugin_name}】SearchProviderOwner 缺少目标方法，跳过搜索上下文桥接")
            return

        orig_sync = reg["orig_sync"] if cur_sync is reg["wrapped_sync"] else cur_sync
        orig_iter = reg["orig_iter"] if cur_iter is reg["wrapped_iter"] else cur_iter
        reg["orig_sync"] = orig_sync
        reg["orig_iter"] = orig_iter
        ctx_var = reg["var"]

        def wrapped_search_all_sites(chain_self: Any, *args: Any, **kwargs: Any) -> Any:
            with reg["lock"]:
                active = bool(reg["subscribers"])
            if not active:
                return orig_sync(chain_self, *args, **kwargs)
            ctx = _extract_context(orig_sync, chain_self, args, kwargs)
            token = ctx_var.set(ctx)
            try:
                return orig_sync(chain_self, *args, **kwargs)
            finally:
                _reset_token(reg, token)

        async def wrapped_iter_torrent_events(chain_self: Any, *args: Any, **kwargs: Any) -> Any:
            with reg["lock"]:
                active = bool(reg["subscribers"])
            if not active:
                async for event in orig_iter(chain_self, *args, **kwargs):
                    yield event
                return
            ctx = _extract_context(orig_iter, chain_self, args, kwargs)
            token = ctx_var.set(ctx)
            try:
                async for event in orig_iter(chain_self, *args, **kwargs):
                    yield event
            finally:
                _reset_token(reg, token)

        setattr(wrapped_search_all_sites, "_mp_ext_search_ctx_bridge", True)
        setattr(wrapped_iter_torrent_events, "_mp_ext_search_ctx_bridge", True)

        reg["wrapped_sync"] = wrapped_search_all_sites
        reg["wrapped_iter"] = wrapped_iter_torrent_events
        SearchProviderOwner._search_all_sites = wrapped_search_all_sites  # type: ignore[method-assign]
        SearchProviderOwner._iter_torrent_events = wrapped_iter_torrent_events  # type: ignore[method-assign]
        logger.debug(f"【{plugin_name}】搜索上下文共享 ContextVar 桥接已启用")


def unregister_search_context_bridge(
    instance_key: int,
    plugin_name: str = "Prowlarr索引器",
) -> None:
    """
    Unregister a plugin instance and restore original SearchProviderOwner methods
    only when the last subscriber across all external indexer plugins stops.
    """
    try:
        from app.chain.search.provider import SearchProviderOwner
    except ImportError:
        return

    reg = getattr(SearchProviderOwner, _REGISTRY_ATTR, None)
    if not isinstance(reg, dict):
        return

    subscriber = (_PLUGIN_TAG, instance_key)
    with reg["lock"]:
        reg["subscribers"].discard(subscriber)
        if reg["subscribers"]:
            return

        orig_sync = reg.get("orig_sync")
        orig_iter = reg.get("orig_iter")
        if orig_sync is not None and getattr(SearchProviderOwner, "_search_all_sites", None) is reg.get("wrapped_sync"):
            SearchProviderOwner._search_all_sites = orig_sync  # type: ignore[method-assign]
        if orig_iter is not None and getattr(SearchProviderOwner, "_iter_torrent_events", None) is reg.get("wrapped_iter"):
            SearchProviderOwner._iter_torrent_events = orig_iter  # type: ignore[method-assign]

        if (
            getattr(SearchProviderOwner, "_search_all_sites", None) is orig_sync
            and getattr(SearchProviderOwner, "_iter_torrent_events", None) is orig_iter
        ):
            reg["orig_sync"] = None
            reg["orig_iter"] = None
            reg["wrapped_sync"] = None
            reg["wrapped_iter"] = None
        logger.debug(f"【{plugin_name}】搜索上下文共享 ContextVar 桥接已清理")


def resolve_effective_keyword(
    keyword: Optional[str],
    ctx: Optional[SearchContext] = None,
) -> Optional[str]:
    """
    Resolve effective English/IMDb search keyword for single-pass search.
    When keyword is Chinese and SearchContext carries mediainfo, falls back to
    mediainfo (en_title / original_title / imdb_id) in one pass.
    """
    if not keyword:
        return None
    kw = str(keyword).strip()
    if not kw:
        return None

    if is_imdb_id(kw):
        return kw

    if not StringUtils.is_chinese(kw) and is_english_keyword(kw):
        return kw

    if ctx is None or ctx.mediainfo is None:
        return None

    mediainfo = ctx.mediainfo
    imdb_id = getattr(mediainfo, "imdb_id", None)
    en_title = getattr(mediainfo, "en_title", None)
    original_title = getattr(mediainfo, "original_title", None)
    names = getattr(mediainfo, "names", None) or []

    def _valid_en(candidate: Any) -> Optional[str]:
        if not candidate:
            return None
        text = str(candidate).strip()
        if text and not StringUtils.is_chinese(text) and is_english_keyword(text):
            return text
        return None

    def _valid_imdb(candidate: Any) -> Optional[str]:
        if not candidate:
            return None
        text = str(candidate).strip()
        if is_imdb_id(text):
            return text
        return None

    if ctx.area == "imdbid":
        candidates = [_valid_imdb(imdb_id), _valid_en(en_title), _valid_en(original_title)]
    else:
        candidates = [
            _valid_en(en_title),
            _valid_en(original_title),
            *(_valid_en(n) for n in names),
            _valid_imdb(imdb_id),
        ]

    for candidate in candidates:
        if candidate:
            return candidate
    return None
