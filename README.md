# admin

[![ci](https://github.com/tidewire/admin/actions/workflows/ci.yml/badge.svg)](https://github.com/tidewire/admin/actions/workflows/ci.yml)

Web admin UI (Go) of the [tidewire SIP server](https://github.com/tidewire/sip-server), served on `http://<host>:8080`:
* spreadsheet-like editor for all tables of the database: edit cells in place, add/delete rows, booleans as checkbox, foreign keys as dropdown. Changes are highlighted and written in one transaction on **Save** (Ctrl+S); a failing constraint writes nothing.
* **Reload registrations** (`uac.reg_reload`), **Restart kamailio** and an RPC console (e.g. `uac.reg_dump`, `ul.dump`)

Image: `ghcr.io/tidewire/admin` with tags `latest` and `sha-<commit>`.

## Environment
| Variable | Description |
|---|---|
| `ADMIN_LISTEN` | listen address, default `0.0.0.0:8080` |
| `DBURL` | `postgres://kamailio:<password>@127.0.0.1:5432/kamailio` |
| `KAMAILIO_CONTAINER` | container name for restarts through the docker API, default `kamailio` |

It talks to [kamailio](https://github.com/tidewire/kamailio) through the jsonrpcs socket in `/var/run/kamailio` (volume shared with kamailio). Restart terminates kamailio via RPC (`core.kill`) and the container's restart policy starts it again. Optionally mount `/var/run/docker.sock` to restart through the docker API and show the container state; this gives the container root access to the host.

**There is no authentication.** Only expose it in a trusted network, e.g. `ADMIN_LISTEN=127.0.0.1:8080`.

## Build
`docker build -t ghcr.io/tidewire/admin .` or locally `go build .`
