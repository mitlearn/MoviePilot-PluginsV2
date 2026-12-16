# -*- coding: utf-8 -*-
"""
Agent tools for JackettIndexer V3 plugin (clone-safe & true async).
"""

import asyncio
from typing import Any, List, Optional, Tuple, Type

from pydantic import BaseModel

from app.agent.tools.base import MoviePilotTool
from app.sdk.plugin import PluginManager

from .models import ListIndexersToolInput, SearchTorrentsToolInput
from .parser import extract_indexer_id, sanitize_url


def _resolve_running_plugins(
    target_class_name: str = "JackettIndexer",
    instance_id: Optional[str] = None,
) -> Tuple[List[Tuple[str, Any]], bool]:
    """
    Find running plugin instances (including V3 virtual clones).

    Returns:
        (active_instances, found_any_instance)
    """
    running = PluginManager().running_plugins or {}
    matched: List[Tuple[str, Any]] = []
    for plugin_id, instance in running.items():
        if instance is None:
            continue
        cls_names = [cls.__name__ for cls in type(instance).__mro__]
        is_match = (
            plugin_id == target_class_name
            or plugin_id.startswith(f"{target_class_name}_")
            or target_class_name in cls_names
        )
        if not is_match:
            continue
        if instance_id and plugin_id != instance_id:
            continue
        matched.append((plugin_id, instance))

    if not matched:
        return [], False

    active = [
        (pid, inst)
        for pid, inst in matched
        if callable(getattr(inst, "get_state", None)) and inst.get_state()
    ]
    return active, True


class SearchTorrentsTool(MoviePilotTool):
    """Jackett搜索种子工具"""

    name: str = "jackett_search_torrents"
    description: str = (
        "Search for torrents across all Jackett indexers. "
        "Use this when the user wants to find movies, TV shows, or music torrents. "
        "Supports keyword search and IMDb ID search (format: tt1234567). "
        "Can filter by media type (movie/tv/music) and specific indexer."
    )
    args_schema: Type[BaseModel] = SearchTorrentsToolInput

    def get_tool_message(self, **kwargs) -> Optional[str]:
        """根据参数生成友好的提示消息"""
        keyword = kwargs.get("keyword", "")
        mtype = kwargs.get("mtype")
        indexer_name = kwargs.get("indexer_name")
        instance_id = kwargs.get("instance_id")

        message = f"正在通过Jackett搜索: {keyword}"
        if mtype:
            message += f" (类型: {mtype})"
        if indexer_name:
            message += f" (索引器: {indexer_name})"
        if instance_id:
            message += f" (实例: {instance_id})"
        return message

    async def run(
        self,
        keyword: str,
        mtype: Optional[str] = None,
        indexer_name: Optional[str] = None,
        instance_id: Optional[str] = None,
        **kwargs,
    ) -> str:
        """执行异步种子搜索，支持 V3 虚拟分身。"""
        try:
            active_instances, found_any = _resolve_running_plugins(
                "JackettIndexer",
                instance_id=instance_id,
            )
            if not found_any:
                return "❌ JackettIndexer 插件未运行"
            if not active_instances:
                return "❌ JackettIndexer 插件未启用"

            async def _search_one(pid: str, inst: Any) -> Tuple[str, List[dict]]:
                items = await inst.async_api_search(
                    keyword=keyword,
                    indexer_name=indexer_name,
                    mtype=mtype,
                    page=0,
                )
                return pid, list(items or [])

            gathered = await asyncio.gather(
                *(_search_one(pid, inst) for pid, inst in active_instances),
                return_exceptions=True,
            )

            results: List[dict] = []
            multi_instance = len(active_instances) > 1
            for item in gathered:
                if isinstance(item, BaseException):
                    continue
                pid, torrents = item
                for torrent in torrents:
                    entry = dict(torrent)
                    if multi_instance:
                        entry["_instance"] = pid
                    results.append(entry)

            if not results:
                return f"📭 未找到结果：关键词 '{keyword}'"

            max_display = 5
            result_lines = [
                f"✅ 找到 {len(results)} 条结果，显示前 {min(len(results), max_display)} 条：\n"
            ]

            for idx, torrent in enumerate(results[:max_display], 1):
                size_gb = torrent["size"] / (1024**3) if torrent.get("size", 0) > 0 else 0
                promo = []
                if torrent.get("downloadvolumefactor") == 0.0:
                    promo.append("🆓")
                elif torrent.get("downloadvolumefactor") == 0.5:
                    promo.append("50%")
                if torrent.get("uploadvolumefactor") == 2.0:
                    promo.append("2xUp")
                promo_str = " ".join(promo)

                site_label = torrent.get("site_name", "")
                if torrent.get("_instance"):
                    site_label = f"{site_label} [{torrent['_instance']}]"

                line = (
                    f"{idx}. {torrent.get('title', '')}\n"
                    f"   大小: {size_gb:.2f}GB | 做种: {torrent.get('seeders', 0)} | 下载: {torrent.get('peers', 0)}\n"
                    f"   站点: {site_label}"
                )
                if torrent.get("grabs"):
                    line += f" | 完成: {torrent['grabs']}"
                result_lines.append(line)
                if promo_str:
                    result_lines.append(f"   促销: {promo_str}")
                result_lines.append("")

            return "\n".join(result_lines)
        except Exception as exc:
            return f"❌ 搜索失败: {sanitize_url(exc)}"


class ListIndexersTool(MoviePilotTool):
    """Jackett索引器列表工具"""

    name: str = "jackett_list_indexers"
    description: str = (
        "List all available Jackett indexers. "
        "Use this when the user wants to know which indexers are registered and available for searching."
    )
    args_schema: Type[BaseModel] = ListIndexersToolInput

    def get_tool_message(self, **kwargs) -> Optional[str]:
        """根据参数生成友好的提示消息"""
        return "正在获取Jackett索引器列表"

    async def run(
        self,
        instance_id: Optional[str] = None,
        **kwargs,
    ) -> str:
        """获取索引器列表，支持 V3 虚拟分身。"""
        try:
            active_instances, found_any = _resolve_running_plugins(
                "JackettIndexer",
                instance_id=instance_id,
            )
            if not found_any:
                return "❌ JackettIndexer 插件未运行"
            if not active_instances:
                return "❌ JackettIndexer 插件未启用"

            sections: List[str] = []
            for pid, inst in active_instances:
                indexers = inst.get_indexers()
                if not indexers:
                    sections.append(f"📋 [{pid}] 当前没有已同步的Jackett索引器")
                    continue

                total = len(indexers)
                private_count = sum(
                    1
                    for idx in indexers
                    if str(idx.get("privacy", "")).lower() not in {"public", "semi-public", "semiprivate"}
                )
                semi_private_count = sum(
                    1
                    for idx in indexers
                    if str(idx.get("privacy", "")).lower() in {"semi-public", "semiprivate"}
                )

                header = (
                    f"📋 **Jackett索引器列表 ({pid})**"
                    if len(active_instances) > 1
                    else "📋 **Jackett索引器列表**"
                )
                lines = [
                    header,
                    f"共 {total} 个索引器（私有:{private_count} | 半私有:{semi_private_count}）\n",
                ]
                prefix = f"{inst.plugin_name}-"
                for idx, indexer in enumerate(indexers, 1):
                    privacy = str(indexer.get("privacy", "private")).lower()
                    if privacy == "public":
                        privacy_icon = "🌐"
                    elif privacy in {"semi-public", "semiprivate"}:
                        privacy_icon = "🔓"
                    else:
                        privacy_icon = "🔒"

                    site_name = str(indexer.get("name") or "Unknown")
                    if site_name.startswith(prefix):
                        site_name = site_name[len(prefix) :]

                    extracted_id = extract_indexer_id(indexer) or "N/A"
                    lines.append(f"{idx}. {privacy_icon} {site_name} ({extracted_id})")
                sections.append("\n".join(lines))

            return "\n\n".join(sections)
        except Exception as exc:
            return f"❌ 获取索引器列表失败: {sanitize_url(exc)}"
