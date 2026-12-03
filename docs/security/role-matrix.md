# Role matrix

Roles are granted per organization (`memberships.roles`); a member may hold
several. The API checks the permission on every request
(`internal/auth/roles.go`); the dashboard uses roles only to hide navigation.
`internal/auth/roles_test.go` spells out every cell below, so a change to the
matrix fails that test until both are updated.

| Permission | dispatcher | quality_reviewer | site_manager | auditor | device_admin |
|---|:-:|:-:|:-:|:-:|:-:|
| `org:read` — see the organization | ✅ | ✅ | ✅ | ✅ | ✅ |
| `members:read` — list members and their roles | — | — | ✅ | ✅ | ✅ |
| `devices:read` — list devices, calibration state | ✅ | ✅ | ✅ | ✅ | ✅ |
| `devices:write` — register and revoke devices | — | — | — | — | ✅ |

## Routes

| Route | Guard |
|---|---|
| `POST /api/v1/auth/login` | none (rate-limited: 10 failures per email per 15 min → 429) |
| `GET /api/v1/auth/session` | session |
| `POST /api/v1/auth/logout` | session + CSRF |
| `GET /api/v1/orgs/{org}/members` | session + membership + `members:read` |
| `GET /api/v1/orgs/{org}/devices` | session + membership + `devices:read` |
| `GET /api/v1/orgs/{org}/devices/{id}` | session + membership + `devices:read` |
| `POST /api/v1/orgs/{org}/devices` | session + CSRF + membership + `devices:write` |
| `POST /api/v1/orgs/{org}/devices/{id}/revoke` | session + CSRF + membership + `devices:write` |

## Answers

| Situation | Status | `code` |
|---|---|---|
| No cookie, or the session is unknown, revoked, idle or expired | 401 | `unauthenticated` |
| State-changing request without the session's `X-CSRF-Token` | 403 | `csrf_failed` |
| Not a member of `{org}`, or `{org}` does not exist | 404 | `not_found` |
| Member without the permission | 403 | `forbidden` |
| Device of another organization, or a malformed device ID | 404 | `not_found` |

Non-members and unknown organizations get the same answer, so organization
slugs cannot be probed. Device lookups always filter by the organization in
the path, so a device ID from another organization is simply not found.
