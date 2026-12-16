# -*- coding: utf-8 -*-
"""
Pydantic data models for JackettIndexer V3 plugin.
"""

from typing import Dict, List, Optional
from pydantic import BaseModel, Field


class SearchTorrentsToolInput(BaseModel):
    """搜索种子工具输入参数"""

    explanation: str = Field(
        ...,
        description="Explanation of why you are using this tool to search for torrents",
    )
    keyword: str = Field(
        ...,
        description="Search keyword or IMDb ID (e.g., 'The Matrix' or 'tt0133093')",
    )
    mtype: Optional[str] = Field(
        default=None,
        description="Media type filter: 'movie', 'tv', or 'music'. Leave empty to search all.",
    )
    indexer_name: Optional[str] = Field(
        default=None,
        description="Specific Jackett indexer ID/name to search. Leave empty to search all indexers.",
    )
    instance_id: Optional[str] = Field(
        default=None,
        description="Optional plugin instance/clone ID when multiple JackettIndexer instances are active.",
    )


class ListIndexersToolInput(BaseModel):
    """列出索引器工具输入参数"""

    explanation: str = Field(
        ...,
        description="Explanation of why you want to list available indexers",
    )
    instance_id: Optional[str] = Field(
        default=None,
        description="Optional plugin instance/clone ID when multiple JackettIndexer instances are active.",
    )


class CategoryItem(BaseModel):
    """Torznab category entry."""

    id: int
    cat: str
    desc: str


class IndexerInfo(BaseModel):
    """Sanitized Jackett indexer metadata (no credentials)."""

    id: str
    name: str
    url: str
    domain: str
    indexer_id: str
    language: str = "en"
    public: bool = False
    privacy: str = "private"
    proxy: bool = False
    category: Dict[str, List[CategoryItem]] = Field(default_factory=dict)


class IndexerMatrixItem(BaseModel):
    """Workbench matrix row for a single Jackett indexer."""

    indexer_id: str
    name: str
    site_name: str
    domain: str
    privacy: str = "private"
    categories: List[str] = Field(default_factory=list)
    category_detail: Dict[str, List[CategoryItem]] = Field(default_factory=dict)
    synced: bool = False
    site_id: Optional[int] = None
    site_active: Optional[bool] = None
    has_rss: bool = True


class CategoryCoverage(BaseModel):
    """Category coverage summary across indexers."""

    movie: int = 0
    tv: int = 0
    music: int = 0


class PluginStatusData(BaseModel):
    """Status payload for JackettIndexer workbench and config view."""

    enabled: bool = False
    host: str = ""
    has_api_key: bool = False
    proxy: bool = False
    cron: str = "0 0 */12 * *"
    online: Optional[bool] = None
    latency_ms: Optional[int] = None
    last_update: Optional[str] = None
    music_enable: bool = False
    total_indexers: int = 0
    synced_sites: int = 0
    category_counts: CategoryCoverage = Field(default_factory=CategoryCoverage)
    indexers: List[IndexerMatrixItem] = Field(default_factory=list)


class TestConnectionRequest(BaseModel):
    """Optional connection overrides for testing unsaved form settings."""

    host: Optional[str] = None
    api_key: Optional[str] = None
    proxy: Optional[bool] = None


class ConnectionTestData(BaseModel):
    """Connection test response payload."""

    online: bool
    latency_ms: Optional[int] = None
    indexer_count: int = 0
    version: Optional[str] = None


class SyncIndexersData(BaseModel):
    """Indexer refresh summary payload."""

    total: int = 0
    filtered_public: int = 0
    filtered_xxx: int = 0
    filtered_music: int = 0
    last_update: Optional[str] = None


class SyncSitesRequest(BaseModel):
    """Request payload for syncing indexers into MoviePilot site management."""

    indexer_ids: Optional[List[str]] = None


class SyncSitesData(BaseModel):
    """Result summary for site management sync."""

    added: int = 0
    skipped: int = 0
    failed: int = 0
    synced_domains: List[str] = Field(default_factory=list)


class RssUrlData(BaseModel):
    """Authenticated RSS URL response payload."""

    indexer_id: str
    rss_url: str


class TrialSearchRequest(BaseModel):
    """Trial search sandbox request body."""

    keyword: str = Field(..., min_length=1)
    indexer_id: Optional[str] = None
    mtype: Optional[str] = None
    page: int = Field(default=0, ge=0)


class TorrentResultItem(BaseModel):
    """Serialized torrent search result."""

    title: str
    description: str = ""
    enclosure: str = ""
    page_url: str = ""
    size: int = 0
    seeders: int = 0
    peers: int = 0
    pubdate: str = ""
    imdbid: str = ""
    downloadvolumefactor: float = 1.0
    uploadvolumefactor: float = 1.0
    site_name: str = ""
    grabs: int = 0
    category: Optional[str] = None


class TrialSearchData(BaseModel):
    """Trial search sandbox response payload."""

    keyword: str
    effective_keyword: Optional[str] = None
    total: int = 0
    items: List[TorrentResultItem] = Field(default_factory=list)
