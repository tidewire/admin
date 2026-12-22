# admin

[![ci](https://github.com/tidewire/admin/actions/workflows/ci.yml/badge.svg)](https://github.com/tidewire/admin/actions/workflows/ci.yml)

Web admin UI (Go) of the [tidewire SIP server](https://github.com/tidewire/sip-server), served on `http://<host>:8080`:
* **Dashboard** (first menu entry and start page, in normal and expert mode): live view, pushed every 2 s as Server-Sent Events (`GET /api/live/stream`, one snapshot: `GET /api/live`). Admin polls kamailio only while a browser has the dashboard open.
  * key figures, left to right: subscribers (registered / configured), trunks (available / configured), calls, calls via rtpengine, encrypted calls
  * **active calls** (`dlg.list_ctx`): who calls whom (subscriber, trunk number or media server service), ringing/connected with a running timer, and the media path as a diagram: direct between the phones, direct to Asterisk, or via rtpengine (trunk calls). Per leg the RTP address, transport (RTP/SAVP …), encryption (SDES, DTLS-SRTP, ZRTP or none) and the codecs of the SDP, the negotiated codec highlighted. Kamailio stores the SDP offer and answer of the call in dialog variables (`sdp_o`, `sdp_a`, also `caller`, `trunk`, `tname`, `svc`); re-INVITEs (hold, codec change) are not followed. For calls via rtpengine admin also queries rtpengine (ng `query`) for packets, packet rate and bandwidth per leg and shows "no RTP" when a leg stopped sending. Transport and encryption of these legs come from rtpengine too, because SRTP of the phone can end there (`trunks.srtp = false`): the phone's leg is then shown as encrypted and the trunk's as plain RTP, also when it changes with a re-INVITE. Only calls with SRTP on every leg count as encrypted calls.
  * **trunks**: up/down (keepalive `trunks.keepalive_up`, registration from `uac.reg_dump` with time left), active incoming and outgoing calls
  * **registered subscribers** (`ul.dump`, unregistered ones are not shown): number of devices, the first two with transport, User-Agent and time left of the registration (contact and source address in the tooltip), further devices in the tooltip of "+n more". Trunk and subscriber cards have the same size; trunks are listed above the subscribers
* **Logging** (second menu entry, in normal and expert mode): live log of every SIP message kamailio receives or sends, one row per message (oldest at the top, newest at the bottom): time, direction (`→ in` received by kamailio, `← out` sent), transport, source, target, start line (replies with the method of their CSeq) and Call-ID. Kamailio mirrors the messages as HEPv3 (siptrace, `trace_mode` 1; TLS decrypted) to admin on `127.0.0.1:9060`; admin keeps the last 10 minutes in memory (at most 50 000 messages / 64 MiB) whether or not a browser is open. Opening the page sends them all, new messages follow as Server-Sent Events (`GET /api/siplog/stream`, batched every 250 ms; a reconnect only fetches what was missed). The list follows new messages while it is scrolled to the bottom; scrolled up it stays put and shows "↓ n new messages". A filter (start line, addresses, Call-ID, users) and **Hide OPTIONS** (keepalives) are remembered in the browser, **Clear view** hides what is shown so far. A click opens the whole message (`GET /api/siplog/{id}`) with the other messages of the same Call-ID on the side (↑/↓ steps through them) and a Copy button. The direction comes from kamailio's sockets (RPC `corex.list_sockets`): a message from one of them is outgoing, its wildcard address is shown as the advertised one. The docker healthcheck is not logged. SRTP keys (`a=crypto`) are replaced by their length and padding, the page has no login.
* the menu lists subscribers, trunks, groups and settings in this order; in normal mode every table is shown as cards of the same size, with a main line and details below (no technical keys): **settings** label and value (see below), **trunks** name with domain and outbound proxy (badges for registration, LAN, inbound, disabled), **groups** name with its trunk and the number of members, **subscribers** username with number, outgoing trunk, groups and whether it is registered. Table `version` is only listed in expert mode.
* the pencil of a card, or **+ Add …** in the toolbar, opens an overlay with the fields of the row in sections (switches for booleans, dropdowns for trunks, chips for groups and inbound networks, show/hide for passwords). **Apply** writes the one row, **Delete** removes it after a confirmation; errors of the database (e.g. a duplicate name or an invalid network) are shown in the overlay. Group membership is edited in the subscriber, the group shows its members read-only. Last registration and its expiry (`reg_last`, `reg_expires`) are shown read-only.
* trunk registration times: kamailio's uac module has no event for a successful trunk registration, so admin polls `uac.reg_dump` every 10 s and writes `trunks.reg_last` (time of the poll that saw the new registration) and `trunks.reg_expires` (`timer_expires` of the record) for registered trunks. The subscriber times are written by kamailio on REGISTER.
* in **Expert** mode (switch top right, remembered in the browser) every table uses the spreadsheet-like editor: edit cells in place, add/delete rows, booleans as checkbox, foreign keys as dropdown. Changes are highlighted and written in one transaction on **Save** (Ctrl+S); a failing constraint writes nothing.
* an icon top right shows changes that kamailio does not use yet (a changed `tls_certificate` needs a restart, a changed `lan_contact` a reload of the registrations), with a button for each. It goes away once kamailio was restarted (detected via its uptime) or the registrations were reloaded from admin.
* **Reload registrations** (`uac.reg_reload`), **Restart kamailio** and an RPC console (e.g. `uac.reg_dump`, `ul.dump`)
* owner of the TLS certificate of kamailio (see below) and health state for the other containers

Image: `ghcr.io/tidewire/admin` with tags `latest` and `sha-<commit>`. It is distroless: built on Arch Linux (pinned to a snapshot of the Arch Linux Archive, `ARG ARCH_SNAPSHOT`), the final image is `FROM scratch` with only the static binary, the CA bundle and `/etc/passwd`/`/etc/group`. There is no shell, so `docker exec admin sh` does not work; `admin -h` lists the commands and variables.

It runs **non-root as uid/gid 10060 (`tidewire`)**, the same user as kamailio: admin writes the certificate file (mode 0600) into the shared volume `kamailio-tls` and creates its RPC client socket in `kamailio-run`, and kamailio has to read the one and answer on the other. The image contains `/tls` and `/var/run/kamailio` owned by 10060, so new named volumes get that owner. **Volumes created by an older (root) image keep their root owner**: change it once before starting the new image, e.g.

```sh
docker compose stop admin kamailio
for v in kamailio-run kamailio-tls; do
    docker run --rm -v "sip-server_$v:/v" alpine chown -R 10060:10060 /v
done
```

(the volume names have the compose project as prefix, see `docker volume ls`).

## Environment
| Variable | Description |
|---|---|
| `ADMIN_LISTEN` | listen address, default `0.0.0.0:8080` |
| `DBURL` | `postgres://kamailio:<password>@127.0.0.1:5432/kamailio` |
| `KAMAILIO_CONTAINER` | container name for restarts through the docker API, default `kamailio` |
| `KAMAILIO_TLS_PEM` | where the TLS certificate of kamailio is written, default `/tls/kamailio.pem` (volume shared with kamailio) |
| `KAMAILIO_RPC_SOCKET` | jsonrpcs socket of kamailio, default `/var/run/kamailio/kamailio_rpc.sock`; admin binds its reply socket in the same directory, so it must be writable for uid 10060 |
| `DOCKER_SOCKET` | docker API socket, default `/var/run/docker.sock` (optional) |
| `SIPLOG_HEP` | UDP address on which admin receives the HEPv3 mirror of kamailio for the Logging page, default `127.0.0.1:9060` (must match `duplicate_uri` of siptrace in `kamailio.cfg`); empty switches the SIP message log off |
| `RTPENGINE_NG` | ng control address of rtpengine for the media counters of the dashboard, default `127.0.0.1:22222` (admin and rtpengine run with `network_mode: host`); empty switches the queries off |

It talks to [kamailio](https://github.com/tidewire/kamailio) through the jsonrpcs socket in `/var/run/kamailio` (volume shared with kamailio). Restart terminates kamailio via RPC (`core.kill`) and the container's restart policy starts it again. Optionally mount `/var/run/docker.sock` to restart through the docker API and show the container state; this gives the container root access to the host. As admin is not root, it also needs the group of the socket: add `group_add: ["<gid>"]` with the gid from `stat -c %g /var/run/docker.sock` on the host (with SELinux also `security_opt: [label=disable]`). Without access admin falls back to `core.kill`.

**There is no authentication.** Only expose it in a trusted network, e.g. `ADMIN_LISTEN=127.0.0.1:8080`.

## Settings
Table `settings` holds one row per setting: `id`, `key` (unique), `format` and `value`. `format` is one of `text`, `number` (integer), `boolean` (`true`/`false`), `pem`, `base64` (binary data) or `pkcs12` (base64 of a DER PKCS#12 container with an empty password). The database checks `number` and `boolean` values, admin checks every `pkcs12` value on **Save** and rejects the whole save if one does not decode or its key does not match the certificate.

In normal mode every setting is a card with its label and value by format (a certificate shows subject, issuer, expiry and key type). The pencil opens an editor for the format: text and number fields, a switch for booleans, a text area for PEM, a file upload for `base64`, and for `pkcs12` a `.p12`/`.pfx` file (with its password) or PEM files with certificate, chain and unencrypted private key. A certificate is previewed before **Apply**; it is stored as PKCS#12 with an empty password. Apply writes the one setting to the database. Settings are added or deleted in expert mode.

API: `GET /api/settings` (cards; binary values only as size and certificate summary) and `POST /api/settings/{key}` with `{"value": "..."}` or `{"file": "<base64 of the file>", "password": "..."}`; `?dryRun=1` only validates.

## TLS certificate
The certificate and private key of kamailio are stored in the setting `tls_certificate` (format `pkcs12`). On start, admin waits for the database and creates a self-signed certificate (ECDSA P-256, 10 years, CN = setting `realm`, IP = host of setting `lan_contact`) if the setting does not exist. It then writes certificate, chain and key as PEM to `KAMAILIO_TLS_PEM`. Saving table `settings` does the same, so deleting the row creates a new certificate. Kamailio reads the file only on start: restart kamailio after a change.

Import your own certificate (PEM with certificate, chain and key):

```sh
openssl pkcs12 -export -in kamailio.pem -passout pass: | base64 | tr -d '\n'
```

Or upload the PEM / `.p12` file in the card of `tls_certificate`. In expert mode, paste the output as value of `tls_certificate` (line breaks are ignored) or `UPDATE settings SET value = '...' WHERE key = 'tls_certificate'`, then save in admin (writes the file) and restart kamailio. Read it back with `base64 -d | openssl pkcs12 -nodes -passin pass:`.

## Post-quantum key exchange
The settings `tls_pqc` and `dtls_pqc` (`prefer`, `require` or `off`, a choice in the settings page) control the hybrid ML-KEM key exchange, see the [sip-server README](https://github.com/tidewire/sip-server#post-quantum-readiness). Admin writes `tls_pqc` as OpenSSL configuration `openssl.cnf` next to the certificate file; kamailio reads it on start, so a change needs a restart. `require` also disables TLS 1.2, which could still use an RSA key exchange. `dtls_pqc` is read by kamailio for every call.

## Health
`GET /healthz` returns 200 `{"db":"ok","tls":"ok"}` when the database is reachable and the certificate file is written, otherwise 503. The image has a `HEALTHCHECK` (`admin healthcheck`, every 2 s during the first 30 s, then every 30 s), so other containers can wait with `depends_on: admin: condition: service_healthy`.

## Build
`docker build -t ghcr.io/tidewire/admin .` (or with another snapshot `--build-arg ARCH_SNAPSHOT=YYYY/MM/DD`; the Go of the snapshot must meet `go.mod`), or locally `go build .`
