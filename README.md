# wdd

**Self-hosted, multi-user web download manager for debrid services.**

wdd unrestricts links, magnets and torrents through your debrid accounts and streams each file straight to the right person's storage: NAS, SFTP, WebDAV, SMB, FTP/FTPS, a wdd client at home, or the browser. One instance, shared by the whole household, without anyone seeing the account passwords.

🌐 Website, screenshots and full documentation: **[gasmi.net/wdd](https://gasmi.net/wdd)**

![wdd: downloads in progress, streamed from the debrid services](docs/screenshot.webp)

---

## Features

- **Multi-user**: each user has their own destination, allowed services and quotas (volume, speed, parallel downloads).
- **Streaming transfers**: files go from the debrid service to the destination without being written to the server's disk, so a small VPS is enough.
- **Ordered fallback**: each link is tried on your active debrid accounts, in the order you choose, until one unrestricts it. Subscription expiry and quotas are tracked.
- **Torrents and magnets**, handled by the debrid service.
- **Resume** after interruptions.
- **Archive extraction** by the wdd client and on the local disk: zip, rar and 7z, multi-volume included, without a password.
- **Browser extension** (Chrome): right-click a link → send it to wdd.
- **Optional AI renaming** with any OpenAI-compatible API, following your own instructions.
- **Encrypted credentials**, API token, statistics, file browser, cleanup rules, themes.
- **Optional VPN exit** (Docker image only).
- **Plugins**: add a debrid service or a language without recompiling.

### Supported services

Real-Debrid, AllDebrid, Debrid-Link, Premiumize, TorBox, World-Debrid, 1fichier, and any service added through a plugin.

### Destinations

wdd client (outbound HTTPS tunnel, no port to open), SFTP, WebDAV, FTP / FTPS, SMB, local disk, browser.

---

## Installation

The [install assistant](https://gasmi.net/wdd/install) asks a few questions and gives the exact commands for your setup.

### Docker

```bash
docker run -d --name wdd \
  -p 8080:8080 \
  -v wdd-state:/state \
  --restart unless-stopped \
  himred/wdd
```

The `/state` volume holds the database and the encryption key. **Back it up and never commit it.**

### Single binary

Builds for Linux `amd64` and `arm64` are available on [gasmi.net/wdd](https://gasmi.net/wdd).

### wdd client

The client runs on a PC or NAS at home and opens an outbound HTTPS tunnel to the wdd server, so files can be delivered home without opening a port on your router. It is available as the `himred/wdd-client` image or as a single binary (Linux `amd64` / `arm64`).

The admin can have a client extract the archives it receives (zip, rar, 7z, multi-volume rar and 7z included); the server does the same for a local disk destination. An archive is extracted once all its volumes are there, then removed: a single file goes next to it, several go in a folder named after it. Archives with a password are left as they are. Extraction is on by default for a new client or local disk, and can be turned off in the destination settings.

---

## Configuration

All environment variables are optional.

| Variable | Default | Description |
|---|---|---|
| `WDD_LISTEN` | `:8080` | Listen address |
| `WDD_STATE` | `./state` (`/state` in the image) | Database and key folder |
| `WDD_PARALLEL` | `0` | Total simultaneous downloads (`0` = only per-user limits apply) |
| `WDD_RATE_LIMIT` | none | Per-transfer speed cap, e.g. `15M` |
| `WDD_ACCOUNT_POLL` | `30m` | How often debrid account status is read (minimum `5m`, or `off`) |
| `VPN_GW` | none | Route all traffic through a VPN container. Docker image only, requires `NET_ADMIN` |

With `VPN_GW` set, wdd stops if the VPN drops rather than sending traffic in the clear. Without a VPN, debrid services see the wdd server's IP address.

---

## Getting started

1. **Set the admin password** from the command line:

   ```bash
   docker exec -it wdd wdd passwd admin
   ```

   At least 10 characters, including a digit, a capital letter and a symbol.
2. **Log in as admin.** The admin account configures the service; it does not download.
3. **Create a destination** and confirm the server fingerprint or certificate. wdd writes a test file before saving it.
4. **Add your debrid accounts** and order them. Links are tried in that order.
5. **Create users**, each with a destination, allowed services and quotas.
6. *(Optional)* Configure AI renaming.
7. Adjust torrent, retention and theme settings.
8. Users log in and start downloading.

---

## Reverse proxy

wdd works behind nginx, Caddy or Traefik. The proxy must:

- pass `/events` (Server-Sent Events) **without buffering**;
- keep the `/agent` **WebSocket** open (used by the wdd client);
- accept request bodies up to **16 MB**;
- forward `X-Real-IP` and `X-Forwarded-Proto`.

Ready-to-use examples for each proxy are in the [FAQ](https://gasmi.net/wdd).

---

## Plugins

- A **debrid service** is a small JavaScript plugin in [`plugins/`](plugins/).
- A **language** is a JSON file in [`web/i18n/`](web/i18n/).

Neither requires recompiling wdd. Contributions are welcome: open a pull request with your plugin.

<!-- TODO: link to a PLUGINS.md with a commented example plugin -->

---

## wdd vs JDownloader

wdd is not a JDownloader replacement for everyone. Pick wdd if you want a server-side, multi-user tool that delivers to several destinations. Stick with JDownloader if you need free hosters with captchas or password-protected archives: wdd requires a debrid or premium account, and only a wdd client or a local disk extracts archives, those without a password.

JDownloader is a product of AppWork GmbH, which is not affiliated with wdd.

---

## Legal notice

wdd is a download client. It does not host, index or link to any content. Use it only for content you have the right to download. You are responsible for complying with the laws of your country and the terms of the services you use.

---

## License

MIT, see [LICENSE](LICENSE).

© 2026 Salim Gasmi
