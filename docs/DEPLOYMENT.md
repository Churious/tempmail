# Deployment Guide

## DNS and network

For a service receiving mail for `example.com` at public IP `203.0.113.10`, configure:

```text
mail.example.com.  A   203.0.113.10
example.com.       MX  10 mail.example.com.
```

An MX record must point to a hostname with an A or AAAA record, not directly to an IP address. Add `example.com` on the Domains page (`/setup.html`), which shows these records with your real values and checks them.

If the domain already receives mail elsewhere, use a subdomain such as `tmp.example.com`. Replacing the MX of a domain in use stops its existing mail.

Allow inbound TCP 25 through the host firewall and cloud security group. Many cloud providers and ISPs block port 25 separately; request removal of that restriction before testing external delivery. SMTP traffic connects directly to port 25 and must not be sent through an HTTP reverse proxy.

## Web access and HTTPS

The compose file publishes the web UI on port 7200. For production, terminate HTTPS at a reverse proxy and forward requests to port 7200. The proxy must support WebSocket upgrades for `/ws/` so live inbox notifications continue to work. Restrict direct public access to port 7200 when the proxy is in place; for example, bind it to `127.0.0.1:7200:8080` in `docker-compose.yml`.

## Domains and admin access

Domains are stored in SQLite and managed from the web UI with the admin password. The first visitor sets that password, so finish setup right after installing or set `ADMIN_PASSWORD` beforehand. Setting `ADMIN_PASSWORD` and restarting also recovers a forgotten password.

`DOMAIN` still works when upgrading: its domains are added at startup and cannot be removed from the web UI. Removing any other domain stops new mail for it; mail already received stays until its mailbox expires.

## Persistent data

Mount `./data` to `/app/data`; it contains the SQLite database and attachments. Back up both together. Authentication tokens are stored only in server memory, while password hashes for explicitly preserved mailboxes are stored in SQLite.

## Frontend network dependency

The current web UI loads Tailwind Play CDN and DOMPurify from jsDelivr. Client browsers therefore need internet access to those CDNs. Bundle these dependencies locally before deploying into a fully offline network.
