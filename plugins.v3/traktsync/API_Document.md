# TraktSync V3 API 文档 (v3.1.0)

所有插件 REST API 均挂载在 `/api/v1/plugin/TraktSync/*`，统一使用 **Bearer JWT 鉴权（`auth: "bear"` + 管理员校验）** 并返回标准 `schemas.Response[T]` JSON 结构：

```json
{
  "success": true,
  "message": "",
  "data": {}
}
```

---

## 端点一览

| 方法 | 路径 | 说明 | 响应模型 |
|---|---|---|---|
| `GET` | `/status` | 获取脱敏配置与认证状态（不返回密钥/令牌明文） | `schemas.Response[TraktStatusData]` |
| `POST` | `/verify_public` | 校验公开账号与公开 Watchlist 可读性 | `schemas.Response[VerifyPublicData]` |
| `POST` | `/device/code` | 申请 Trakt OAuth Device Code | `schemas.Response[DeviceCodeData]` |
| `POST` | `/device/poll` | 轮询 Device Flow 授权状态（`pending` / `slow_down` / `expired` / `denied` / `already_used` / `authorized`） | `schemas.Response[DevicePollData]` |
| `POST` | `/device/disconnect` | 断开 OAuth 授权（清除令牌并保留历史记录） | `schemas.Response[DeviceDisconnectData]` |
| `GET` | `/history` | 分页与多维筛选同步历史（`keyword`、`source`、`media_type`、`action`、`page`、`page_size`） | `schemas.Response[HistoryListData]` |
| `POST` | `/history/delete` | 按 `(media_source, media_id, season)` 删除历史，可选 `delete_subscribe` 精确删除对应季订阅 | `schemas.Response[HistoryDeleteData]` |
| `POST` | `/sync` | 触发同步（请求体 `{"scope": "all" \| "watchlist" \| "custom_lists"}`） | `schemas.Response[SyncResultData]` |

---

## Trakt 上游 API 使用说明

- **公开账号模式**：
  - `GET https://api.trakt.tv/users/{username}?extended=full`
  - `GET https://api.trakt.tv/users/{username}/watchlist/{movies|shows|seasons}`
  - `GET https://api.trakt.tv/users/{username}/lists/{list_id}/items`
  - 仅携带 `trakt-api-version: 2` 与 `trakt-api-key: {client_id}`。
- **OAuth Device Flow 模式**：
  - `POST https://api.trakt.tv/oauth/device/code`
  - `POST https://api.trakt.tv/oauth/device/token`
  - `POST https://api.trakt.tv/oauth/token`（`grant_type: "refresh_token"`，动态阈值 `remaining < max(3600, int(expires_in * 0.15))`）
  - `GET https://api.trakt.tv/sync/watchlist/{movies|shows|seasons}`
