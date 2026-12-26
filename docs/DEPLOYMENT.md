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

## Limits

Login and restore attempts allow a burst of 10 per client, then one every 30 seconds. Mailbox creation allows a burst of 20, then one per minute. Behind a reverse proxy, forward `X-Forwarded-For` so clients are told apart; it is only trusted from private or loopback addresses.

Mail beyond `MAX_STORAGE_MB` or `MAX_MAILBOX_MB` is refused with a temporary SMTP error, so senders retry later. SMTP accepts 40 connections at once, 10 per public address.

## Container user

The container starts as root only to give `/app/data` to the unprivileged `tempmail` user (UID 10001), then runs as that user. Files in `./data` on the host therefore belong to UID 10001.

## Updating

Rebuild with `docker compose up -d --build`. The compose file pulls the current Go base image each time, which picks up Go security fixes.
