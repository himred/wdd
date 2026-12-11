# wdd - Web Direct Downloader

Self-hosted, multi-user web download manager for debrid services
(Real-Debrid, AllDebrid, Debrid-Link and others). Share your debrid accounts
across the household and route every download straight to each user's
storage: over SFTP, WebDAV, SMB, FTPS, or a built-in client tunnel.

**Presentation, screenshots and install assistant: <https://gasmi.net/wdd>**

## Install

The images are on Docker Hub: `himred/wdd` (server) and `himred/wdd-client`
(client), built by `./build.sh`. Binaries for Linux amd64 and arm64 are on
<https://gasmi.net/wdd>. The state of the server (database, keys) lives in
`/state`: keep it in a volume.

    docker run -d --name wdd -p 8080:8080 -v wdd_data:/state himred/wdd:latest

### First start: the admin password

On an empty database, wdd creates the user `admin` **without a password**:
nobody can log in until one is set. Set it from the command line, in the
container:

    docker exec -it wdd wdd passwd admin

The password is asked for, or read from the standard input
(`echo 'Xxxxxx-xx-1' | docker exec -i wdd wdd passwd admin`). It needs 10
characters at least, with a digit, an upper case letter and a symbol
(anything but a letter or a digit).
The same command sets a lost password again, for any user, and ends the
sessions of that user.

Then log in as `admin` in the web interface: the other users, the debrid
accounts and the destinations are created there.

### Local disk

A destination of kind "Disque local" (Réglages > Destinations > Ajouter une
destination > Disque local) writes the files in `/downloads` of the server container, or in
a sub-directory of it: no client, no connection. Bind a directory of the host
there:

    docker run -d --name wdd -p 8080:8080 -v wdd_data:/state \
      -v /path/to/downloads:/downloads himred/wdd:latest

Without it, the destination shows as unreachable ("aucun dossier monté sur
/downloads"). The files belong to the user wdd runs as (root in the image):
add `--user` to write them as someone else, the state directory must then be
writable by that user. Every access goes through `os.Root`: nothing above the
directory is reached, not even through a symbolic link. Free space, file
browser, cleanup rules and speed test work as for a client.

### SFTP server

A destination of kind "Serveur SFTP" (Ajouter une destination > Serveur SFTP)
writes the files on a server that wdd reaches by SSH: nothing to install
there. wdd logs in with a key it makes (the page shows its line for
`~/.ssh/authorized_keys`; the private key never leaves wdd) or with a
password. Before sending anything, wdd shows the fingerprint of the server
key to confirm; a server whose key changes later is refused. wdd then
creates the directory if needed and writes a test file. The password and the
private key are encrypted in the database, like the debrid credentials, and
never sent to the pages.

### WebDAV server

A destination of kind "WebDAV" (Ajouter une destination > WebDAV) writes the
files on a WebDAV server: Nextcloud, ownCloud, a NAS, Apache... It takes the
WebDAV address, a user, a password (for Nextcloud, an app password) and a
directory under that address, created when missing. With Nextcloud,
recognized by an address in `remote.php/dav/files/<user>/`, wdd sends the
file in chunks of 64 MiB (its chunked upload), and a cut resumes from the
last full chunk. On any other server, the file goes in one PUT, and a cut
starts it again. A certificate the system does not trust (self-signed NAS)
is shown with its SHA-256 fingerprint to confirm; wdd then accepts that
certificate only. The free space is the quota the server gives, when it
gives one.

### FTP server

A destination of kind "Serveur FTP" (Ajouter une destination > Serveur FTP)
writes the files on an FTP server: a box, a NAS, a seedbox. FTPS (AUTH TLS on
port 21) is the default; implicit FTPS (port 990) and plain FTP (password
and files in clear, for the local network only) are offered. The upload
resumes after a cut (REST). A self-signed certificate is confirmed by its
fingerprint, as for WebDAV. FTP gives no free space.

For both, wdd logs in and writes a test file before keeping the
destination; the password is encrypted in the database and never sent to the
pages.

### SMB share

A destination of kind "Partage SMB" (Ajouter une destination > Partage SMB)
writes the files on a share of a NAS or a Windows machine, in SMB 2 or 3,
for a wdd that runs on the same local network: never open SMB to the
Internet. It takes the server, the share, a directory of it (created when
missing), a user, a password and, for a Windows domain, the domain. wdd logs
in and writes a test file before keeping it; the password is encrypted in
the database and never sent to the pages. No mount on the host is needed.

### Languages

The interface speaks French and English. Each user picks a language in the
settings (General); Automatic follows the browser, English when wdd does
not have its language. The texts live in one file per language,
`web/i18n/<code>.json`: adding a file adds a language, see
`web/i18n/README.md`.

### Settings (environment)

| Variable | Default | |
|---|---|---|
| `WDD_LISTEN` | `:8080` | listen address |
| `WDD_STATE` | `./state` (`/state` in the image) | database and keys |
| `WDD_SECRET` | `secret.key` of the state | key (base64) of the stored credentials; the file is created at random if missing |
| `WDD_PARALLEL` | `0` | downloads at once, all users together (0: only each user's own limit) |
| `WDD_RATE_LIMIT` | none | speed limit per transfer, e.g. `15M` (K, M, G) |
| `WDD_ACCOUNT_POLL` | `30m` | interval of the readings of the debrid accounts (5m at least), `off` for none |
| `WDD_CLIENT_IMAGE` | `wdd-client` | client image shown in its install command |
| `VPN_GW` | none | address of a VPN container: all traffic goes out through it (needs `cap_add: NET_ADMIN`); the container stops rather than going out in clear |
| `VPN_BYPASS` | none | host names reached outside the VPN, comma separated |

`WDD_WEB`, `WDD_PLUGINS`, `WDD_SKINS` and `WDD_EXTENSION` point to the files
of the interface; the image sets them.

Keep `secret.key` (or `WDD_SECRET`) with the database: without it the stored
debrid credentials cannot be read.

### Log

Every line wdd writes on its standard output is also kept in the database
(table `log`), tied to the destination, the user and the job it names. The
admin reads it all in the page Journal (`/log`); a user reads the log of his
destination in the page État, without what other users did there.

The admin sets in Réglages > Traces how long the history (finished jobs) and
the log are kept, for ever by default (setting `retention`); older entries
are removed every night (4:00 server time) unless the switch "Nettoyage
automatique" is off, not when the durations are saved nor at a restart: a
wrong value can be set back until then. The red button "Nettoyer maintenant"
counts what exceeds the saved durations (`GET /api/retention/preview`), asks,
then removes it at once (`POST /api/retention/clean`). The quotas do not depend on
the history.
