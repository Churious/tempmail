# API Reference

Protected endpoints use `Authorization: Bearer <token>`.

| Method | Endpoint | Description |
|---|---|---|
| POST | `/api/v1/mailboxes` | Create mailbox |
| POST | `/api/v1/mailboxes/preserve` | Preserve mailbox |
| POST | `/api/v1/mailboxes/restore` | Restore mailbox |
| GET | `/api/v1/mailboxes/:address/messages` | List messages |
| GET | `/api/v1/messages/:id` | Read message |
| DELETE | `/api/v1/messages/:id` | Delete a message and its attachments |
| GET | `/api/v1/attachments/:id/download` | Download attachment |
| WS | `/ws/:address?token=<token>` | Live events |

The `token` query parameter works only for `/ws/`. Too many requests return `429`, and creating a mailbox when the server is at its limit returns `503`.

## Domains

`POST /api/v1/mailboxes` accepts an optional `domain`. When omitted, the first domain added is used.

`GET /api/v1/setup` is public and returns `admin_configured` and the list of `domains`. The endpoints below need the bearer token returned by `admin/setup` or `admin/login`, valid for 12 hours or until the server restarts.

| Method | Endpoint | Description |
|---|---|---|
| POST | `/api/v1/admin/setup` | Set the admin password (first run only, no token) |
| POST | `/api/v1/admin/login` | Log in (no token) |
| GET, POST | `/api/v1/admin/domains` | List or add domains |
| GET | `/api/v1/admin/domains/:domain` | DNS records to register, DNS provider, existing MX |
| POST | `/api/v1/admin/domains/:domain/check` | Check A/AAAA, MX, and port 25 |
| DELETE | `/api/v1/admin/domains/:domain` | Remove a domain |
| PUT | `/api/v1/admin/public-ip` | Override the public IP; an empty value restores detection |

## Mailbox retention

`POST /api/v1/mailboxes` accepts an optional `retention` value: `10m`, `1h`, `24h`, or `lifetime`. When the field is omitted, the server applies `DEFAULT_TTL_HOURS` and returns the effective value in the `retention` response field.

```json
{
  "local_part": "demo",
  "retention": "1h"
}
```

Creating a mailbox with `lifetime` disables automatic expiration but does not set a recovery password. Its in-memory token becomes invalid when the server restarts. To make a temporary mailbox recoverable, call `POST /api/v1/mailboxes/preserve` with its bearer token and a password of 8–72 bytes before access is lost. A preserved mailbox can then obtain a new token through `POST /api/v1/mailboxes/restore`.

Deleting a message through `DELETE /api/v1/messages/:id` also deletes every attachment linked to that message. Individual attachment deletion is not supported.
