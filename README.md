# admin

[![ci](https://github.com/tidewire/admin/actions/workflows/ci.yml/badge.svg)](https://github.com/tidewire/admin/actions/workflows/ci.yml)

Web admin UI (Go) of the [tidewire SIP server](https://github.com/tidewire/sip-server), served on `http://<host>:8080`:
* tables get their own views step by step; so far **settings** is shown as cards (see below). Tables without an own view, and every table in **Expert** mode (switch top right, remembered in the browser), use the spreadsheet-like editor: edit cells in place, add/delete rows, booleans as checkbox, foreign keys as dropdown. Changes are highlighted and written in one transaction on **Save** (Ctrl+S); a failing constraint writes nothing.
* an icon top right shows changes that kamailio does not use yet (a changed `tls_certificate` needs a restart, a changed `lan_contact` a reload of the registrations), with a button for each. It goes away once kamailio was restarted (detected via its uptime) or the registrations were reloaded from admin.
* **Reload registrations** (`uac.reg_reload`), **Restart kamailio** and an RPC console (e.g. `uac.reg_dump`, `ul.dump`)
* owner of the TLS certificate of kamailio (see below) and health state for the other containers

Image: `ghcr.io/tidewire/admin` with tags `latest` and `sha-<commit>`.

## Environment
| Variable | Description |
|---|---|
| `ADMIN_LISTEN` | listen address, default `0.0.0.0:8080` |
| `DBURL` | `postgres://kamailio:<password>@127.0.0.1:5432/kamailio` |
| `KAMAILIO_CONTAINER` | container name for restarts through the docker API, default `kamailio` |
| `KAMAILIO_TLS_PEM` | where the TLS certificate of kamailio is written, default `/tls/kamailio.pem` (volume shared with kamailio) |

It talks to [kamailio](https://github.com/tidewire/kamailio) through the jsonrpcs socket in `/var/run/kamailio` (volume shared with kamailio). Restart terminates kamailio via RPC (`core.kill`) and the container's restart policy starts it again. Optionally mount `/var/run/docker.sock` to restart through the docker API and show the container state; this gives the container root access to the host.

**There is no authentication.** Only expose it in a trusted network, e.g. `ADMIN_LISTEN=127.0.0.1:8080`.

## Settings
Table `settings` holds one row per setting: `id`, `key` (unique), `format` and `value`. `format` is one of `text`, `number` (integer), `boolean` (`true`/`false`), `pem`, `base64` (binary data) or `pkcs12` (base64 of a DER PKCS#12 container with an empty password). The database checks `number` and `boolean` values, admin checks every `pkcs12` value on **Save** and rejects the whole save if one does not decode or its key does not match the certificate.

In normal mode every setting is a card of the same size with its value by format (a certificate shows subject, issuer, expiry and key type). The pencil opens an editor for the format: text and number fields, a switch for booleans, a text area for PEM, a file upload for `base64`, and for `pkcs12` a `.p12`/`.pfx` file (with its password) or PEM files with certificate, chain and unencrypted private key. A certificate is previewed before **Apply**; it is stored as PKCS#12 with an empty password. Apply writes the one setting to the database. Settings are added or deleted in expert mode.

API: `GET /api/settings` (cards; binary values only as size and certificate summary) and `POST /api/settings/{key}` with `{"value": "..."}` or `{"file": "<base64 of the file>", "password": "..."}`; `?dryRun=1` only validates.

## TLS certificate
The certificate and private key of kamailio are stored in the setting `tls_certificate` (format `pkcs12`). On start, admin waits for the database and creates a self-signed certificate (ECDSA P-256, 10 years, CN = setting `realm`, IP = host of setting `lan_contact`) if the setting does not exist. It then writes certificate, chain and key as PEM to `KAMAILIO_TLS_PEM`. Saving table `settings` does the same, so deleting the row creates a new certificate. Kamailio reads the file only on start: restart kamailio after a change.

Import your own certificate (PEM with certificate, chain and key):

```sh
openssl pkcs12 -export -in kamailio.pem -passout pass: | base64 | tr -d '\n'
```

Or upload the PEM / `.p12` file in the card of `tls_certificate`. In expert mode, paste the output as value of `tls_certificate` (line breaks are ignored) or `UPDATE settings SET value = '...' WHERE key = 'tls_certificate'`, then save in admin (writes the file) and restart kamailio. Read it back with `base64 -d | openssl pkcs12 -nodes -passin pass:`.

## Health
`GET /healthz` returns 200 `{"db":"ok","tls":"ok"}` when the database is reachable and the certificate file is written, otherwise 503. The image has a `HEALTHCHECK` (`admin healthcheck`), so other containers can wait with `depends_on: admin: condition: service_healthy`.

## Build
`docker build -t ghcr.io/tidewire/admin .` or locally `go build .`
