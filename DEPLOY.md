# Deploying smokestack

smokestack is a single static binary with an embedded web interface and a
local SQLite database. There is no runtime, no external database and no
container required. A small VM (1 vCPU, 1 GB RAM, 10 GB disk) comfortably
probes a few hundred targets.

## Contents

1. [Requirements](#1-requirements)
2. [Install in one command](#2-install-in-one-command) — and [from source](#building-from-source)
3. [Put it behind HTTPS](#3-put-it-behind-https)
4. [First steps](#4-first-steps)
5. [Updating](#5-updating)
6. [Publishing your own releases](#6-publishing-your-own-releases)
7. [Backups](#7-backups)
8. [Troubleshooting](#8-troubleshooting)
9. [Uninstalling](#9-uninstalling)
10. [Probe isolation and performance](#10-probe-isolation-and-performance)
11. [IPv6 and traceroutes](#11-ipv6-and-traceroutes)
12. [Container image (tests)](#12-container-image-tests)
13. [Federation: what protects what](#13-federation-what-protects-what)
14. [Probes on other machines](#14-probes-on-other-machines)
15. [Retention per resolution](#15-retention-per-resolution)

---

## 1. Requirements

| | |
|---|---|
| OS | Any Linux with systemd: Debian 11+, Ubuntu 20.04+, RHEL/Alma/Rocky 8+ |
| CPU | amd64 or arm64 |
| Network | Outbound ICMP and TCP towards your targets; one inbound HTTPS port |
| Tools | `curl` (or `wget`) and `unzip` (or `python3`) — present on most images |

The probe sends ICMP from the host itself, so **the host's network is what is
being measured**. Run it inside the AS whose latency you want to publish.

## 2. Install in one command

From a release package:

```sh
curl -fsSLO https://github.com/nkglfr/smokestack/releases/latest/download/install.sh
sudo sh install.sh --admin-email noc@example.net
```

Or with a package you already downloaded:

```sh
sudo sh install.sh --package smokestack-0.2.1-linux-amd64.zip --admin-email noc@example.net
```

Already logged in as root, as on a fresh Debian or Ubuntu server? Run the
same commands without `sudo` (a minimal Debian does not even ship it).

It takes under a minute. At the end, the installer prints the back-office
address and the **master account password — write it down, it is shown once**.

**Or with Docker**, for a test or if you already run everything in
containers:

```sh
docker run -d --network host --cap-add NET_RAW \
  -v smokestack-data:/var/lib/smokestack ghcr.io/nkglfr/smokestack:latest
```

> ⚠️ **A container measures less accurately than a native install.** The host
> network is mandatory, macOS and Windows measure Docker's virtual machine
> rather than your network, and signed in-place updates with automatic
> rollback do not apply. Read [section 12](#12-container-image-tests) before
> publishing measurements from a container. Started in a container, the
> service says so in its log and in the back-office.

No release published yet, or you prefer to build it yourself? Install from
source (Go 1.22 or later):

```sh
apt install -y git make golang-go
git clone https://github.com/nkglfr/smokestack && cd smokestack
make build
sudo sh install.sh --package dist/smokestack --admin-email noc@example.net
```

### What the installer does

| Step | Detail |
|---|---|
| Verifies the package | Binary checksum against the manifest, architecture, then `smokestack selftest` |
| Creates a system user | `smokestack`, no shell, no home |
| Lays out the files | `/opt/smokestack/releases/<version>/` + `current` symlink |
| Writes the configuration | `/etc/smokestack/config.json`, **only if it does not exist yet** |
| Installs two systemd units | `smokestack` (web) and `smokestack-probe` (probe), hardened, see [section 10](#10-probe-isolation-and-performance). The probe is `PartOf=` the web service, so stopping or restarting one does the same to the other |
| Creates the master account | And prints its password |
| Adds a `smokestack` command | Always runs as the service user, even under `sudo` |

**Two services, one executable.** In the default `external` probe mode there
are two units running the same binary, so a `smokestack` process in `ps`
after you stopped `smokestack.service` is the probe, not the web service
coming back. `PartOf=` makes `systemctl stop smokestack` stop both; on an
instance installed before that, stop them together:

```sh
systemctl stop smokestack smokestack-probe
systemctl status smokestack smokestack-probe      # both inactive
```

**Do not replace the binary in place.** A running process holds it open, so
overwriting `/opt/smokestack/releases/<version>/smokestack` fails with *text
file busy*. Releases sit side by side and `current` is a symlink switched
atomically — `smokestack update <package>.zip`, the back-office, or re-running
`install.sh --package` all do that, and none of them need the service stopped
first.

Options:

| Option | Default | |
|---|---|---|
| `--package FILE` | latest release | A `.zip` package or a binary you built |
| `--admin-email ADDR` | `admin@<hostname>` | Master account login |
| `--ip IP` | `127.0.0.1` | Listen IP of the web interface: keep it on localhost behind a reverse proxy; `0.0.0.0` (IPv4) or `::` (IPv4 and IPv6) for all interfaces |
| `--port PORT` | `8080` | Listen port |
| `--listen IP:PORT` | — | Older combined form of `--ip` and `--port` |
| `--public-url URL` | — | Public address of this instance. It becomes `federation.base_url`, and **pairing refuses to start without it**: a peer needs an address to reach this instance back. Set it later in `/etc/smokestack/config.json` if you skip it here |
| `--yes` | — | Never ask questions (automation). Questions are also skipped when the script does not run in a terminal |
| `--lang CODE` | `en` | Default language of the public pages: `en`, `da`, `de`, `es`, `fr`, `it`, `nb`, `nl`, `pt`, `sv` |
| `--embedded` | — | Run the probe inside the web service (one process, for very small servers) |
| `--no-service` | — | Skip systemd (containers, custom supervisors) |

On a first installation run from a terminal, the installer asks for the
listen IP and port of the web interface; press Enter to keep the default
(`127.0.0.1` and `8080`). It checks that a specific address really exists on
the server, since the service could not start otherwise. There is no question
when `--ip` or `--port` is given, with `--yes`, on an upgrade, or when the
script does not run in a terminal.

Running the installer again on an installed server **upgrades it in place**
and keeps the configuration and the data.

### Building from source

For anyone who prefers doing it by hand, or who wants a binary built on their own machine rather than a downloaded package. Go 1.22 or later is the only build dependency; there is no C toolchain, no node, no asset pipeline. The web interface is embedded in the binary.

```sh
git clone https://github.com/nkglfr/smokestack
cd smokestack
make build                  # produces dist/smokestack and prints its version
```

`make build` is a single `CGO_ENABLED=0 go build -trimpath`, so the result is one static binary that runs on any Linux of the same architecture. To build it yourself, without make:

```sh
CGO_ENABLED=0 go build -trimpath \
  -ldflags "-X main.Version=$(git describe --tags --always) -X main.BuildDate=$(date -u +%Y-%m-%d)" \
  -o smokestack .
```

The version and build date are injected at link time. A binary built without them reports `dev`, which is harmless but makes the update check useless, since it cannot tell what it is running.

**Cross-compiling** is a matter of two variables, the binary being static:

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o smokestack-arm64 .
```

**Installing what you built**, with the same layout, service units and user as a release package:

```sh
sudo ./install.sh --package dist/smokestack     # or: make install
```

**Running it without installing anything**, which is the quickest way to try it. The data directory is not a flag: it comes from `data_dir` in the configuration file, and a configuration file that does not exist is written with the defaults on first start. So point `-config` at a path of your own:

```sh
mkdir -p try && cd try
cat > config.json <<'EOF'
{ "data_dir": "./data", "listen": "127.0.0.1:8080" }
EOF
sudo setcap cap_net_raw+ep ../dist/smokestack   # ICMP needs the capability
../dist/smokestack -config ./config.json
```

It creates its databases under `./data`, installs a three-target demo set, serves `http://127.0.0.1:8080`, and prints a setup code to enter at `/admin` to create the first account — the code is also written to `data/setup-code`. `-listen`, `-ip` and `-port` override the listen address without touching the file. Without the capability it still starts, but ICMP targets fail and say so; TCP targets work. Run from an arbitrary directory it also says that in-place updates are unavailable, which is expected: they need the `/opt/smokestack/releases/<version>/` layout that `install.sh` creates.

**Checks before proposing a change**: `make test` runs `go vet ./...` and the test suite, which is what the CI runs too. `make tidy` keeps `go.mod` in order. `make dist` builds the release packages locally, and additionally verifies the branding variables.

### File layout

```
/opt/smokestack/releases/0.2.1/smokestack    binaries, one folder per version
/opt/smokestack/current -> releases/0.2.1    active version
/opt/smokestack/previous -> releases/0.2.0   rollback target
/etc/smokestack/config.json                  configuration (root:smokestack 0640)
/etc/smokestack/smokestack.env               listen IP and port of the web interface
/etc/smokestack/release-keys.pub             extra trusted release keys
/var/lib/smokestack/                         databases, archive spool, keys, backups
```

Nothing under `/var/lib/smokestack` is ever served over HTTP: the web
interface is embedded in the binary, there is no document root.

## 3. Put it behind HTTPS

By default smokestack listens on `127.0.0.1:8080` (this machine only) and
expects a TLS reverse proxy in front.

### Changing the listen address

The listen IP and port live in `/etc/smokestack/smokestack.env`:

```sh
SMOKESTACK_LISTEN_IP=127.0.0.1
SMOKESTACK_LISTEN_PORT=8080
```

| `SMOKESTACK_LISTEN_IP` | Meaning |
|---|---|
| `127.0.0.1` | this machine only (default, behind a reverse proxy) |
| `0.0.0.0` or `*` | all IPv4 interfaces |
| `::` | all IPv4 and IPv6 interfaces |
| an address, e.g. `192.0.2.10` or `2001:db8::10` | that address only (no brackets needed for IPv6) |

Edit the file, then `systemctl restart smokestack`; the log confirms the
address in use (`journalctl -u smokestack | grep listening`). Re-running the
installer with `--ip` or `--port` rewrites the file; without them it keeps
it. Ports below 1024 work too, the service is allowed to bind them.

The same settings can be given as flags (`-ip`, `-port`) or in
`config.json` (`listen_ip`, `listen_port`). Flags win over environment
variables, which win over `config.json`. An invalid value stops the service
with a message naming the faulty setting.

Exposing the interface directly (`0.0.0.0`) is fine on a trusted network or
for a test. On the Internet, keep `127.0.0.1` and use a reverse proxy: the
session cookie is only marked `Secure` over HTTPS.

**Caddy** (automatic certificates) — `/etc/caddy/Caddyfile`:

```
latency.example.net {
    reverse_proxy 127.0.0.1:8080
}
```

**nginx**:

```nginx
server {
    listen 443 ssl http2;
    server_name latency.example.net;
    # ssl_certificate ... (certbot --nginx)

    client_max_body_size 210m;          # update packages uploaded from the back-office

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header Forwarded "for=$remote_addr;proto=$scheme";
        proxy_set_header X-Forwarded-Proto $scheme;
    }
    location /api/v1/live {             # server-sent events
        proxy_pass http://127.0.0.1:8080;
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

`Forwarded` is the header of RFC 7239, which supersedes the ad-hoc `X-Forwarded-For`. smokestack reads both — `Forwarded` first — so an existing configuration keeps working, and `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;` remains valid if you already have it. The form above is preferable for one more reason than its age: it states the address nginx actually saw and nothing else, where `$proxy_add_x_forwarded_for` appends to whatever the client sent.

Either header is trusted **only when the proxy runs on the same host** (connection from the loopback), and only its **last** element is used — a proxy appends the peer it saw, so anything a client put there itself is pushed to the left and ignored. If the proxy is on another machine, login rate limiting applies to the proxy's address.

## 4. First steps

### The targets a fresh instance starts with

A new installation creates four targets: RIPE Atlas anchors in Amsterdam, Zurich, Santiago and Tokyo. They are a starting point, and they are deliberately not public DNS resolvers.

An **anchor exists to be measured**. Its operator installed it for that, which is consent actually given — where nobody ever asked Cloudflare, Quad9 or Google whether every new installation of a monitoring tool could start pinging them. "Everybody does it" is not an authorisation, and a tool that ships pointing at three American platforms also teaches, on its first screen, that those are what the internet is made of. Anchors are run by research networks, universities, exchange points and operators in many countries, which is both more accurate and a better first lesson.

**Replace them.** The targets worth watching are your transit providers, your exchange points, and the services your users actually depend on. The anchors are there so the first screen is not empty and so you can tell within a minute whether the probe works; they are not a monitoring plan. Delete them once you have your own — deleting a target archives it, so the history you built in the meantime survives.


1. Open `https://latency.example.net/admin` and log in with the printed credentials.
### Search engines

Public pages are indexable out of the box. The service gives each one a
title, a description, a canonical address, language alternates for the ten
shipped languages, social cards and structured data, plus a summary readable
**without JavaScript** listing every public target and its current state —
without that summary a crawler would see an empty page, since the interface
is built in the browser.

- each target has a readable address, `/t/<name>`, which is what visitors
  paste and what gets indexed; older `#t=<id>` links keep working;
- `/sitemap.xml` lists the public pages and every public target, and updates
  itself as targets come and go;
- `/robots.txt` points at the sitemap and keeps crawlers out of `/admin` and
  the API;
- private targets appear in none of this;
- the back-office always carries `noindex`.

Turn it off in *Instance → Publisher page* if the instance is meant to stay
out of search results: every page then carries `noindex`, the sitemap
disappears and `robots.txt` refuses everything.

The canonical addresses use the **Website** field of the publisher page. Set
it to the address visitors use, otherwise they fall back to the host of the
request.

### Atom feed

`/feed.atom`, and `/t/<name>/feed.atom` for one target, let anyone subscribe
to planned maintenance and the events you publish, with no account and no
e-mail address. Every public page advertises them and the footer links to the
first. The incidents the instance detects are **not** in them until you tick
*Publish detected incidents in the Atom feed* in *Instance → Publisher page*:
that turns the live state already on the home page into a dated 30-day record
pushed to every subscriber, which is your call to make. Even then, an
incident stays out if it is shorter than the alert delay, opened during a
maintenance window that stops alerts or measurement, belongs to a target
with alerts off, or was decided by a probe you have since disabled. The
entry ids are built from the **Website** field, so set it before the feed is
shared — a reader that sees the host change sees every entry as new.

### Being reachable without publishing your address

By default the public *About* page carries a **contact form** instead of your
email address: an address on a public page ends up on spam lists. Messages
land in *Accounts → Messages* in the back-office, with the sender's address so
you can reply from your own mail client — the instance never sends mail on a
visitor's behalf.

In *Instance → Publisher page*, **how visitors reach you**:

| Mode | What the page shows |
|---|---|
| **Contact form** | The form; messages land in *Messages*. Your address stays private |
| **Email address** | The address, assembled in JavaScript: a harvester reading the HTML finds nothing |
| **Links** | Links to your own tools (support portal, social account…), one per line as `Label \| URL` |
| **Nothing** | No contact block at all |

The form can carry a **robot check**: a built-in proof-of-work challenge. There
is nothing to read, so it works in every language; there is no third-party
service, so no visitor data leaves your instance; it is invisible to a person
and costs a bot about a second of computation per message, on top of the
three-messages-per-hour limit.

Other settings:

| Setting | Effect |
|---|---|
| Contact form on the public page | on by default; off removes the form |
| Also publish the general email address | off by default |
| Notify this address of new messages | never public; used only if SMTP is configured in *NOC alerting*. Without SMTP, messages simply wait in the back-office |

Safeguards on the form: at most 3 messages per hour and per IP address, a
hidden field that bots fill and humans do not, a message between 10 and 4,000
characters, addresses validated, and any attempt at inserting mail headers
refused. Name, address and message stay on your instance until you delete
them, which the form states to the visitor.

2. **Publisher page**: organisation, **AS number**, NOC contact, default language.
   The AS number enables the *Host network* page (RIPEstat + PeeringDB).
3. **Targets and categories**: create your categories (they can be renamed
   or deleted later), then add your targets. A new target is measured right
   away, so its first result appears within seconds instead of waiting a whole
   interval; **Check now** repeats that on demand. **Edit** changes anything
   later, including the category and the protocol. For a TCP target, the host
   and the port are separate fields, with the usual ports suggested. The star
   marks *critical targets*, always shown at the top of the home page.

   **Deleting a target archives it**: its measurements stay, its name becomes
   free again so a target of the same name can be recreated, and the new one
   never inherits the old measurements. Archived targets are listed under the
   target list, where each can be **purged for good** — target and
   measurements — as a separate, deliberate action.

   The host is cleaned when you save: a tab or spaces around a pasted
   address, a whole URL (`https://example.net/page` keeps `example.net`),
   brackets around an IPv6 address, a trailing dot, invisible characters from
   a web page. A pasted `host:port` fills the port field. Anything that cannot
   be a host is refused with the reason — two addresses pasted at once, for
   instance, rather than being glued together into a name that would never
   answer.
   **Ready-made targets** offers well-known public services with gentle
   settings: public resolvers in IPv4 and IPv6, a few HTTPS endpoints, and
   French university time servers taken from the RENATER list, all with a
   stable address. Tick what you want, their category is created if needed.
   Entries already configured are shown as added. No pool name is offered, for
   the reason given under *A single target never answers*. Each target is **public**
   or **private**: a private target is measured like any other and visible in
   the back-office, but never appears on the public pages nor in the public API
   — useful for a test, an internal address or a customer link. Switch it at any
   time with the *Visibility* button in the target list.
4. **Users**: create accounts for your team (roles: viewer, editor, admin, master).
5. **Language**: public pages exist in English (reference), Danish, Dutch, French, German, Italian, Norwegian (Bokmål), Portuguese, Spanish and Swedish. Visitors get their
   browser's language automatically; the default for everyone else is set in
   the *Publisher page*, at install time (`--lang fr`) or from the command line:

   ```sh
   smokestack languages                 # available languages and the current default
   smokestack languages -default fr
   ```

   To add or fix a language without rebuilding, copy `en.json` from the
   repository (`web/i18n/`) to `/var/lib/smokestack/i18n/xx.json`, translate it,
   then click **Reload** in *Instance → Languages*: missing keys fall back to
   English and are listed there.

If you skipped the installer's account creation, the service prints a one-time
setup code: `journalctl -u smokestack | grep setup` — or run
`sudo smokestack user add -email you@example.net`.

### Scripts and automation: an API key, not the admin token

The `admin_token` of `config.json` still works as a bearer token, but it acts
as master and belongs to nobody. Give Ansible, Terraform, a CI job or a
Prometheus scraper a key of its own instead, with the least role it needs —
from *Accounts → API keys*, signed in as the account the script acts for, or
on the host:

```sh
sudo smokestack apikey create -email noc@example.net -name ansible -role admin -days 365
sudo smokestack apikey list
sudo smokestack apikey revoke -id 3
```

The target and category routes currently need admin, so a playbook that
manages them needs an admin key. A scraper that only reads the public
endpoints, private targets included, does with viewer.

The key is printed once, alone on standard output, and only its hash is
stored. Send it as `Authorization: Bearer ssk_…`. It acts with the lower of
its own role and the account's current one, never as master, cannot create
accounts or keys or change the account's password, and it is deleted with
the account when that is disabled or deleted. One key per script is what
keeps revocation cheap and the audit log readable: every entry the audit log
writes for a request made with a key — shares, probes and their tokens,
pairing, updates — names the account and the key. Changes to targets,
categories, events, site settings, storage and federation peers, among
others, are not written to the audit log, with a key or without.

Revoking a key does not withdraw what was made with it. After a leak, look
for share links, probe tokens and federation peers created while it was out,
and revoke those too.

`ssk_` followed by 64 hexadecimal digits is the pattern to give a secret
scanner or a log filter. A key found where it should not be is matched in the
list by its first characters, then revoked.

## 5. Updating

Every update is a signed `.zip` package. Whatever the method, smokestack:

1. checks the Ed25519 signature, the platform and the binary checksum;
2. runs the new binary's self-test;
3. backs up `config.db`;
4. switches the `current` link atomically and restarts in place;
5. **rolls back by itself** if the new version fails to start three times.

### From the back-office

*Instance → Updates*: upload the package, review version and signature, click
**Install and restart**. The page reloads when the new version answers.
A **Revert to X** button returns to the previous version at any time.

### From the command line

```sh
sudo smokestack update smokestack-0.2.2-linux-amd64.zip
sudo smokestack rollback
```

### Automatic updates

Two independent settings, in *Instance → Updates*:

| Setting | Default | What it does |
|---|---|---|
| **Check regularly for new versions** | on | Looks for a new release and shows it in the back-office and the log. Never installs anything. |
| **Install new versions automatically** | off | When a newer release is found, downloads, verifies and installs it by itself. |

**When it checks.** Once 2 minutes after each start of the service, then at
the interval chosen in *Instance → Updates*: every 6 hours, **every day (the
default)**, every week or every month. The setting is read again after each
check, so a change takes effect without restarting. The **Check now** button
checks immediately; like the regular check, it never installs by itself.

**Skipping versions is harmless.** A server checking once a week, or switched
off for a month, installs the newest release directly, whatever versions came
in between: releases are complete binaries, not increments, and database
changes are applied on start whichever version they come from. Tested from a
0.1.0 server that jumped straight to 0.1.4, keeping its data.

**Where versions come from.** `update.manifest_url`, by default the
`latest.json` of the project's latest GitHub release. Pre-releases (a version
with a hyphen, such as `0.2.0-rc1`) are never offered: GitHub leaves them out of
the latest release. To follow your own builds or a mirror, point
`manifest_url` to your own `latest.json`.

**What happens when a new version is found**, with automatic installation on:

1. the log says `new version available: 0.1.1 (current 0.1.0)`;
2. the package for this server's platform is downloaded over HTTPS only, and
   its checksum is compared with the one announced in `latest.json`;
3. the package **must be signed by a trusted key**, without exception: the
   `allow_unsigned` setting only ever applies to manual uploads;
4. the new binary runs its self-test, then `config.db` is backed up to
   `/var/lib/smokestack/backups/`;
5. the service switches to the new version and restarts in place, which takes
   a few seconds. The isolated probe keeps measuring meanwhile, then restarts
   itself on the new version: no measurement is lost;
6. after 60 seconds of normal operation the update is confirmed
   (`update to 0.1.1 confirmed` in the log). If the new version fails to start
   three times, the previous one is restored automatically.

Each automatic update appears in the history of *Instance → Updates* with
**auto** as its author.

**Requirements.** An installation made with `install.sh` (the log says
`in-place updates unavailable` otherwise), and outbound HTTPS to `github.com`
and `release-assets.githubusercontent.com` (where GitHub serves release files).

**Installing without waiting.** When a version is available, *Instance →
Updates* shows an **Install it now** button next to it: it downloads, verifies
and installs it immediately, rather than waiting for the next check.

**Following it.**

```sh
journalctl -u smokestack | grep -iE "new version|update"
```

A failed automatic update is logged as `automatic update to X: <reason>` and
retried at the next check; the running version keeps working.

**Which mode to choose.** Automatic installation suits most servers: releases
are signed, tested before switching, and rolled back if they fail. If you
prefer to decide, keep only the regular check: the back-office then shows
*version X available*, and you install it in one click.

### Configuration (`/etc/smokestack/config.json`)

```json
"update": {
  "enabled": true,
  "auto_check": true,
  "auto_apply": false,
  "check_interval_hours": 24,
  "manifest_url": "https://github.com/nkglfr/smokestack/releases/latest/download/latest.json",
  "trusted_keys_file": "/etc/smokestack/release-keys.pub",
  "allow_unsigned": false
}
```

| Field | Meaning |
|---|---|
| `enabled` | `false` forbids any in-place update: binaries then only change when you re-run the installer |
| `auto_check`, `auto_apply` | initial values of the two settings above; once changed in the back-office, the back-office value wins |
| `check_interval_hours` | hours between two checks, 1 to 720 (default 24). The back-office value wins once changed |
| `manifest_url` | where to look for new versions |
| `trusted_keys_file` | extra trusted signing keys, one `ed25519:…` line each, on top of the key built into the binary |
| `allow_unsigned` | accept unsigned packages **uploaded by hand** (tests only); never used by automatic updates |

After editing the file, restart the service: `systemctl restart smokestack`.

### Notes on versions

What each version brings is listed in [CHANGELOG.md](CHANGELOG.md). Two points
matter when rolling back:

- **0.1.2** introduces `/etc/smokestack/smokestack.env` for the listen address.
  Versions 0.1.1 and earlier do not read it: after a rollback to one of them,
  the service would listen on the address in `config.json` (`listen`), or on
  the default `127.0.0.1:8080`.
- **0.1.1** contains the same code as 0.1.0 (it was tagged before the changes
  were pushed). Use 0.1.2 or later.

## 6. Publishing your own releases

Releases are built and signed by GitHub Actions, from a tag you push or from the workflow you start by hand. Both doors lead into the same build, so nothing can differ between them.

**Once** (on any machine with Go, a GitHub Codespace works well):

```sh
make release-key                 # creates release.key (secret) and prints the public key
                                 # without make: go run . release keygen -out .
```

- append the printed `ed25519:...` line to `release.pub` and commit it: every
  binary built afterwards trusts that key;
- in the GitHub repository settings, add the **secret**
  `SMOKESTACK_RELEASE_KEY` with the content of `release.key`, and the
  optional **variable** `OFFICIAL_URL` with your website address (the
  footer links to the GitHub repository until you set it);
- store `release.key` offline and delete it from the build machine.
  **Never commit it** (it is in `.gitignore`).

**Each release**, either way:

```sh
git tag v0.2.2 && git push origin v0.2.2
```

or *Actions → release → Run workflow*, with `0.2.2` as the version. The dispatched run refuses a version that is already tagged — overwriting one would change what instances have already installed — creates the tag itself on the current `main`, and then does exactly what a tag push does.

### Writing an entry, and why the shape matters

The release workflow reads a section straight out of `CHANGELOG.md` and publishes it as the release notes, so what is written there is what an operator reads on the release page. That is the reason for the shape below, and the reason it is worth respecting.

An entry leads with **one bold sentence saying what changed**, then breaks the substance into short paragraphs under it — the reasoning, the trade-off, what it costs. Detail is welcome; a wall of it is not. A reader scanning a release page for what concerns him must be able to stop after the first line of each entry, and a reader who wants the reasoning must be able to find it without reading three hundred words as one block.

A useful ceiling, from experience rather than principle: **no paragraph beyond roughly a hundred words.** Entries once reached four hundred and eighty-five in a single unbroken bullet, which nobody reads. Where several points are parallel — the guards on a feature, the switches on a setting — a nested list or a small table says it better than a sentence with three semicolons.

Lines are not wrapped by hand: GitHub decides the width.

### Rebuilding an image without burning a version

The container image is built by `image.yml`, which the release workflow calls and which also runs on its own from *Actions → image → Run workflow* with a tag. An image build can fail for reasons that have nothing to do with the release it accompanies — a registry outage, a skipped job — and the remedy for that should not be a new version number. Running it by hand rebuilds and pushes the image for an existing tag; it refuses a tag that does not exist, and refuses anything that is not a version tag, so nothing unreleased can be pushed behind a version.

A pre-release tag (`v0.6.2-rc1`) pushes only its own tag: `latest` stays where it is, which matches what the release job already does for automatic updates.

### The approval gate on dispatched releases

Set this up once, in *Settings → Environments → New environment → `release`*, with yourself under **Required reviewers**. A dispatched run then stops and waits for your click before it tags or publishes anything; a pushed tag never waits, because pushing it was already the decision.

Without that environment the gate is an empty formality: the run publishes as soon as it is started. The reason to have it is that starting a workflow needs far less than a shell with push rights — an agent session, a phone, a collaborator with write access — and publishing a release is the one action in this repository that reaches machines you do not control, since instances with automatic updates install it by themselves. Worth one click.

The version must be described in [CHANGELOG.md](CHANGELOG.md), either in a
section named exactly `## X.Y.Z` or in the `## Unreleased` section where
pending work is written until a number is chosen. The release **stops** if
neither exists; on `main` the same check is only a warning, so a
documentation lag never turns the build red. **After a release, rename
that section to the version that went out**: `scripts/changelog-check.sh`,
run by the CI, refuses a tag without its own section and a section without
its tag, and checks that sections are in descending order. The workflow reads it as
the release notes and stops before publishing anything if neither exists,
which is what keeps the changelog and the published versions from drifting
apart. After a release, rename `## Unreleased` to the version you tagged.

Let git pick the number, so it can never collide with an existing tag:

```sh
git tag $(git describe --tags --abbrev=0 | awk -F. '{printf "%s.%s.%d", $1, $2, $3+1}') && git push origin --tags
```

A tag with a hyphen (`v0.2.0-rc1`) is published as a **pre-release**: it can
be downloaded and installed by hand, but servers with automatic updates never
install it. Use this to test a version before offering it to everyone.

Pushing the tag is all it takes. Do **not** create the release with the
*Create a new release* button of the GitHub interface: the workflow creates
it itself and would fail if it already exists. Follow the build in the
**Actions** tab; when it is green, the release page lists the two packages,
`install.sh`, `latest.json` and `SHA256SUMS`.

The `release` workflow runs the tests, builds linux amd64 and arm64, signs
the packages and publishes them with `latest.json`, `install.sh` and
`SHA256SUMS`. Instances with automatic updates install it within
`check_interval_hours`.

To build locally instead: `make dist OFFICIAL_URL=... REPO_URL=...`.

**Dependencies** are kept current by Dependabot (weekly pull requests for Go
modules and CI actions). CI runs the tests on each; merge, then tag.

**Rotating the key:** generate a new pair, add the new public key to
`release.pub` next to the old one, release once, then remove the old key in
the following release.

**Trusting only your own keys.** By default an instance trusts the keys
embedded in its binary *plus* those of `trusted_keys_file`. An operator who
builds his own packages, or who does not want to depend on any upstream key,
puts the word `exclusive` on the first line of that file: the embedded keys
are then dropped and only the ones listed there can sign an update.

```
# /etc/smokestack/release-keys.pub
exclusive
ed25519:AAAA...your own key...
```

The log says so at start (`trusting only the 1 key(s) of …`). A binary
built from your own fork with your key in `release.pub` is the other way to
get there.

## 7. Backups

| What | Where | How |
|---|---|---|
| Configuration, users, targets | `/var/lib/smokestack/config.db` | `sqlite3 config.db ".backup /backup/config.db"` |
| Recent measurements | `/var/lib/smokestack/metrics.db` | same, or rely on S3 archiving |
| Federation identity | `/var/lib/smokestack/fed.key` | copy it: peers pinned its fingerprint |
| Settings | `/etc/smokestack/` | copy |

`config.db` is also backed up automatically before every update into
`/var/lib/smokestack/backups/` (last five kept).

## 8. Troubleshooting

| Symptom | Check |
|---|---|
| Service does not start | `journalctl -u smokestack -u smokestack-probe -n 50` |
| Probe log says `the probe needs CAP_NET_RAW` | The probe unit was edited: `AmbientCapabilities=CAP_NET_RAW` is required |
| Is the probe healthy? | Back-office dashboard, *Measurement pipeline* card: last measurement age, dropped measurements |
| One target at 100 % loss | The target list in the back-office now shows **why** under its name: name not resolved, IPv6 unavailable on this probe, or no reply at all. See *A single target never answers* below |
| All targets at 100 % loss | Outbound ICMP filtered? `ping -c3 1.1.1.1` from the host. The log says `ICMP probe unavailable` if the raw socket was refused. |
| "In-place updates unavailable" | The binary must run from `/opt/smokestack/releases/<v>/`: re-run the installer |
| Package rejected: unknown signature | The signing key is not in `release.pub` nor `/etc/smokestack/release-keys.pub` |
| Upload fails behind nginx | `client_max_body_size 210m;` |
| Lost the admin password | `sudo smokestack user add -email other@example.net` creates another master |
| Health check | `curl -s http://127.0.0.1:8080/healthz` → `ok` |
| A target appears several times on the home page | It is faulty *and* critical *and* in a category. The **Unique targets** box at the top of the faults section keeps it in one place — hover its blue marker for the details; the choice is remembered in the visitor's browser |
| The back-office on a phone | The menu slides over the page and closes when a screen is chosen; the target list shows one card per target, with its host and category under the name |
| Too much loss on one target | Rate limiting, a rotating name or a real path problem: the wiki page [Configuring targets](https://github.com/nkglfr/smokestack/wiki/Configuring-targets) tells the three apart and gives the settings to use |
| Nobody can reach you | The *About* page shows the contact form, not your address. Check it is enabled in *Publisher page*, and look in *Messages* |
| Interface unreachable from a browser | By default it listens on `127.0.0.1` only: set `SMOKESTACK_LISTEN_IP=0.0.0.0` in `/etc/smokestack/smokestack.env` and restart, or use a reverse proxy. Check the firewall too. |
| `listen address: ... invalid` in the log | Fix the value named in the message in `/etc/smokestack/smokestack.env` |
| `curl: (22) ... 404` when downloading `install.sh` | No release has been published yet: install from source (section 2) or publish one (section 6) |
| `sudo: command not found` | You are root already: run the command without `sudo` |

### Where alerts go: notification channels

*Instance → Notification channels* holds everything that delivers an alert.
Several channels can run side by side, and every channel receives both the
alerts about your own targets and the federation NOC alerts.

| Channel | What it needs |
|---|---|
| **Email (SMTP server)** | server, port, security (`starttls`, `tls` or `none`), username and password if needed, sender, recipients |
| **Email (local sendmail)** | the binary (`/usr/sbin/sendmail` by default), sender, recipients — for a server that already relays mail, with no credentials to store |
| **Webhook (JSON)** | a URL; receives `{"subject": …, "body": …}` |
| **Slack** | an incoming webhook URL |
| **Microsoft Teams** | a webhook URL (connector or Workflows) |
| **Telegram** | a bot token and a chat id |
| **Twilio** | account SID, auth token, sender and recipients. A `whatsapp:+…` sender sends over WhatsApp |
| **OVHcloud SMS** | application key, application secret, consumer key, SMS service name, recipients. Requests are signed as the OVH API expects |
| **GatewayAPI** | an API token and recipients |

Two things worth knowing:

- **Chat and SMS get a shortened message**: the subject and the first useful
  lines, without the traceroute — unreadable on a phone. Email and webhook
  carry the whole thing, traceroute included.
- **Test every channel** with the button next to it. It sends a real message
  and reports what the provider answered. A channel that has never been
  tested is a channel that fails the night it matters.

Secrets are stored but never shown again: they come back as `********`, and
leaving that in place keeps the stored value.

### Being warned about your own targets

*Federation → My targets alerting* sends an alert when one of your targets
stays in incident longer than you choose (5 minutes by default). A traceroute
is taken the moment the incident opens, and its path — compared with the last
healthy one — travels in the message, so the person reading it at 3 a.m. knows
where it breaks without opening anything.

| Setting | Effect |
|---|---|
| After how long | Sustained incident before anyone is woken up; a blip alerts nobody |
| Silence between two alerts | Per target, 6 hours by default: a flapping link does not alert every hour |
| Recipients | Email addresses, never published |
| Webhook | Optional, works without SMTP |
| Tell me when it is over | A recovery notice, on by default |

Alerting can be switched off **per target** with the *Alerts* button in the
target list, or the checkbox in the target form: useful for something you
watch on the graphs but never want to be woken up for. A new target is
alerted on by default. A target left out is still measured, and its incidents
are still recorded and listed — only the message is not sent.

Emails leave through the channels above. The older *NOC alerting* settings
(SMTP and webhook) still work beside them, so an instance configured before
channels existed keeps alerting. *NOC alerting* warns a **peer's** NOC
about **their** network. The two are separate: one is about the others,
this one is about you. Incidents are recorded either way, alerting off
included, and listed on the same screen.

### Graphing and alerting from Prometheus

`GET /metrics` serves the instance in the Prometheus text format, so a
Grafana that already watches the rest of your network can watch this too.
It takes the same credentials as the API, from the viewer role up, and
includes private targets. The `admin_token` from `config.json` works; it is
the master key, so keep the file that holds it readable by Prometheus only.

```yaml
# prometheus.yml
scrape_configs:
  - job_name: smokestack
    scheme: https
    scrape_interval: 15s
    authorization:
      credentials_file: /etc/prometheus/smokestack.token   # or credentials: "<token>"
    static_configs:
      - targets: ['smokestack.example.net']
```

Scrape over HTTPS, or from the host itself: the token travels in a header.

Each target is labelled `target` (its slug), `target_id`, `category`,
`proto` and, for what a probe measured, `probe`. Figures are those of the
last pass, and dates are Unix timestamps, so ages and remaining lives are
computed in the query. A round trip or a loss is left out once its pass is
older than both three of the target's intervals and five minutes, rather
than repeated: a probe that stops reporting takes its figures with it, and
only its last pass timestamp stays.

| To watch | PromQL |
|---|---|
| Median round trip, in ms | `smokestack_target_rtt_median_seconds * 1000` |
| Targets in crit, per probe | `smokestack_target_status{state="crit"} == 1` |
| A probe silent for five minutes | `time() - smokestack_probe_last_report_timestamp_seconds > 300` |
| Certificates expiring within 14 days | `(smokestack_target_certificate_expiry_timestamp_seconds - time()) / 86400 < 14` |
| Measurements that never reached the database | `increase(smokestack_measurements_dropped_total[10m]) + increase(smokestack_measurements_write_failed_total[10m]) > 0` |

`smokestack_target_status` appears a minute after the service starts: it is
what the alerter works out on each round. No host, port or address is
exported, since what Prometheus stores is not bound by this instance's
visibility settings. Every family is listed in
[DESIGN.md](docs/DESIGN.md#8-api).

### Where the logs are

Four places, in this order:

1. **The target list in the back-office** shows, under a target's name, why
   its last pass failed. That is the fastest answer.
2. ***Accounts → Service log*** in the back-office: the last 500 lines the
   service wrote, with a filter and an optional five-second refresh. Kept in
   memory, for when you have no shell at hand. With an isolated probe, that
   process logs on its own side and the page says so.
3. **The service log itself**, one line when a target starts failing and one
   when it comes back:

   ```sh
   journalctl -u smokestack -u smokestack-probe -f      # native install
   docker compose logs -f                               # container
   ```

   ```
   target "Transit Paris" (192.0.2.1): no reply to 10 ICMP echo requests sent to 192.0.2.1 …
   target "Transit Paris" (192.0.2.1): answering again
   ```
4. **The raw archive**, hourly NDJSON files under
   `/var/lib/smokestack/raw/` or on S3, which carry every pass with its
   error, for a post-mortem.

### What a TCP target actually checks

A TCP target opens a connection and measures the time the TCP handshake
takes. **No HTTP request is made and no status code is read**: a service
answering `403 Forbidden`, `401` or `500` is a service that is up, and it is
measured like any other. Only a refused connection, a timeout or a
resolution failure counts as a failure.

So if a TCP target on port 80 fails while `wget` works from the same host,
the status code is not the reason. The message under the target's name says
which one it is — most often a target created without a port, which now says
so explicitly.

### Reaching the NOC of a network on the path

In the traceroutes screen, each hop that belongs to a known AS carries a
**NOC** button. It shows what that network declares about itself in
PeeringDB — its NOC contact first, then technical and peering contacts, with
email and phone — along with its peering policy, its PeeringDB page and its
looking glass when it declares one.

It also writes the mail for you: the subject names both AS numbers and the
destination, and the body states who measures, from where, since when, and
which hop is involved. **Attach a share link** creates a read-only link to
the target and puts it in the message, so the other side can check the
measurement instead of taking your word for it.

Two things worth knowing. PeeringDB only serves **publicly visible** contacts
to an anonymous caller; a network may declare more to a signed-in user, and
the `peeringdb_api_key` in the configuration fetches those. And this lookup
is reserved to the back-office: exposing it publicly would turn your instance
into an open proxy in front of PeeringDB.

### Sharing one target: troubleshooting across networks

**What this is for.** When a path degrades between two networks, the hard
part is not describing the problem — it is proving it to someone who does not
see what you see. A transit provider's support asks for a traceroute; you
send a screenshot; they answer that their monitoring shows nothing. Three
days go by.

A share link replaces all of that with your own measurement, opened in a
browser by the other side: a year of percentiles towards that one
destination, the loss, and the traceroutes taken **exactly when** the path
degraded, compared with the last healthy path. The page says who measured and
from where, so the figures mean something to a stranger.

A concrete case. Your customers report slow transfers towards a network
reachable through one of your two transits. You have a target on it,
measuring every minute. You create a link and put it in the ticket:

- the provider's NOC sees the median jump from 14 to 60 ms every day between
  20:00 and 23:00, not a vague "it is slow in the evening";
- they see the loss, and that it only affects **that** path — your other
  targets are elsewhere and are not shared, which also means they see nothing
  of the rest of your monitoring;
- they see the traceroute of the degraded moments and the hop where it
  changed, which usually names the congested link straight away;
- the other AS can compare with their own view of the same path, and answer
  with something verifiable instead of an assertion.

The same link serves a peer investigating an asymmetry with you, and a
customer asking about their own link. It stays useful after the incident:
the history proves the fix worked, or that it did not.

**How it works.** **Share** next to a target creates a read-only link, valid
for the number of days you choose (0 for no expiry), with a note so you
remember which ticket or which AS it was for.

- the link opens **that one target and nothing else**, even a private one;
- it is never indexed — the page carries `noindex` and `robots.txt` excludes
  `/s/`, because a token in a URL is a credential;
- a target that hides its address keeps hiding it through the link;
- *Share links* lists them all with their use count and last use, and
  **Revoke** cuts access immediately.

The token is stored **hashed**: a copy of the database hands over no working
link, and the link is shown once, when created. Creations and revocations are
in the audit log.

### Addresses on public pages

By default a visitor sees the **network** of an address, never the address: `142.251.XXX.XXX` for IPv4, `2a00:1450:XXXX:XXXX::` for IPv6 — two octets or two groups, the same order of disclosure in each family. It applies everywhere an address would otherwise appear to somebody who is not logged in:

- the **host** of a target given as a literal address;
- the **address actually probed**, shown under the route of a target given by name — the one value on the page the operator never typed;
- a **pinned** address;
- the **description indexed by search engines**, which is the most durable place an address can end up.

**Host names are untouched.** A name is not an address, and it is what says which service the page is about: masking `www.example.net` would only make the page useless. For the same reason a target whose host is a well-known address stays readable, because its title carries the identity — *Google Public DNS (IPv6)* says what `2001:4860:XXXX:XXXX::` no longer does.

Logged in, you see every address whole. The masking is about what a passer-by, a search engine or the holder of a share link gets.

*Settings → Addresses on public pages* turns it off, for an operator who publishes addresses deliberately — a public looking glass, a set of reference targets whose addresses are the point. The switch is instance-wide; for a single target whose address must stay private altogether, *hide the address on the public page* in the target's own settings removes it from the page entirely rather than masking it.

### Anycast destinations

An anycast address is one address served from many places. Which instance answers you is a routing decision, remade continuously by networks you do not control, and it can change without anything being wrong. The measurements then step: a median that moves from 8 ms to 34 ms because the nearest instance withdrew, not because a link degraded.

**Nothing pins this away.** Pinning freezes the address measured, and with anycast the address was never the ambiguity — the same address is a different machine depending on where the packets end up. A name resolving to several addresses is a different problem with a real fix; this one has none, and it is worth saying so rather than implying the tool has it covered.

What the instance does give you, on an anycast target:

- **the route map shows the divergence.** Several branches towards the same destination means the traceroutes did not arrive the same way, which is the signature of having been served by different instances;
- **a route change is recorded as an event**, with the AS path before and after. On an anycast target these are frequent and are not incidents: they are the reading, not the alarm. Nobody is alerted for them;
- **a latency step that coincides with a route change** is almost always an instance change. A step with no route change is worth looking at.

Two habits make such a target readable:

- **raise its thresholds**, or turn its alerting off. A target whose median legitimately steps between two plateaux will otherwise warn every time the world reroutes;
- **read the percentile bands rather than the median alone.** Two plateaux in one graph is normal here; a band that widens on one plateau is the thing worth a ticket.

If what you want is the health of one specific instance rather than of the service, target that instance's unicast address, when the operator publishes one. Measuring the anycast address answers a different and equally legitimate question — *what does a user in my network actually get* — and that answer includes the rerouting.

### A target states which family it measures

The address family is a choice made at creation: **IPv4** or **IPv6**. Older versions also offered **Auto**, which resolved a name to IPv4 when there was one and fell back to IPv6 otherwise — without saying which it had done.

Auto is no longer offered for a new target, because it is ambiguous by construction. The resolution happens per pass, so a name that gains or loses a record changes the family, and therefore the destination and the transit, inside a single series. The result is a graph holding two different paths with no way to tell them apart a month later. It is the same defect as a rotating pool name measured as one target, and it is fixed the same way: by refusing to mix.

Targets already on Auto keep working and keep the option in their form, since removing it silently would change what they measure. The back-office names the situation on each of them: which family the last 24 hours actually used, or a warning when they used **both**, with a button to state it. Stating it changes nothing about the measurements, only about what the next one is guaranteed to do.

### IPv4 and IPv6: a pair of targets

A name that has both an A and an AAAA record is two destinations, not one. The two families cross different transit, arrive with different latency, and fail independently — an operator can lose IPv6 entirely for a day without a single IPv4 packet going missing. Measuring them as one series would average that away, which is precisely what you want to see.

So smokestack keeps them as two targets, and offers to build the pair: **Also IPv6** next to a target copies it — same host, protocol, port, interval, packets, spacing, timeout, thresholds, retention — and sets the copy to the other family, as `<name>-v6`. Each of the two public pages then carries a link to the other, so the comparison is one click away.

A target left on **automatic** is set to **IPv6** when you build the pair, and the new half is `<name>-v4`. Automatic never stated a family, so nothing deliberate is being overridden, and the bare name is worth giving to the family that is not the legacy one. If the name has no AAAA record there is no pair to build and the action says so, rather than creating a target that can only fail. On a target that already states IPv4, *Also IPv6* leaves its name alone and adds `<name>-v6`: a deliberate choice is not rewritten.

Two limits worth knowing. A target whose host is a **literal address** has no twin, since an address belongs to one family: add the other address as its own target. And a pair is recognised by what it measures — same host, protocol and port, the other family — rather than by a stored link, so a pair you built by hand years ago is recognised as one, and renaming either side does not break it.

### Parameters on a category, inherited by its targets

Configuring twenty targets identically, one by one, is work nobody should do twice — and changing them afterwards is the same work again. A category therefore lends its parameters to its targets: **interval, packets, spacing, timeout, retention, reference traceroute interval and the three thresholds**. Not the host, the protocol, the port or the address family, which are what makes a target a target rather than a copy of its neighbours.

The binding is **dynamic**. Nothing is copied into a target at creation: a field left empty reads the category's value every time, so changing the category changes what every inheriting target measures, at once. The cascade is the category, then what the binary ships (20 packets spaced by 500 ms every 60 s, 2 s timeout), and the first value found going down wins.

Two things make that safe to use:

- **each field says how far it reaches.** *Parameters* on a category shows, next to every field, how many of its targets currently take their value from it. An edit that retunes twelve targets says so before you save it, not after somebody notices the graphs changed shape;
- **a category cannot break a target.** Values are checked against the same limits a target's own face, and against every target that inherits them: a 10-second interval lent to a target sending 30 packets is refused, naming the target, rather than quietly producing a burst that cannot fit.

**Retention is the exception to the dynamic binding.** Saving *Keep (days)* on a category deletes nothing by itself. Click *Preview saved retention…*: it lists how many targets would start following the limit and, for every tier including the daily one and the traceroutes, roughly how many extra rows the next purge would remove. Confirming applies it to exactly those targets. The preview is valid for ten minutes; if the targets or the duration change in the meantime, you are asked to preview again. A target that joins the category later, by creation, move, restore or *Make its targets inherit…*, waits for its own approval, so moving a target cannot silently discard its history. Changing the duration suspends the category limit until you apply it again, and setting it to zero stops it. Every apply is written to the audit log. The API equivalent is `POST /api/v1/admin/categories/{id}/retention/preview`, then `PUT /api/v1/admin/categories/{id}/retention` with `{"token": "..."}`, admin only.

**Existing targets all carry explicit values**, so a category parameter changes nothing for them until you say so. *Make its targets inherit…* clears the fields you have set on the category, on every target of that category, in one action — with the list spelled out in the confirmation. Measurements are untouched: only what the next one does changes.

A target's own form shows the difference plainly. An empty field means inherit, and a line under the fields says what the target will actually measure if they stay empty, and from where. A field that holds a number states it, and no category change will move it.

### Thresholds, per target

What separates **ok**, **warn** and **crit** is settable, per target and for the instance as a whole. The shipped defaults are the values that were hardcoded before: warn above **0.4 %** loss, critical above **3 %**, and warn when the median is more than **1.4×** the seven-day baseline. *Settings → Default thresholds* changes them for every target, and each target's own form overrides them where it matters.

A zero in a target's field means "follow the instance", so a target created before these existed behaves exactly as it did.

Two cases this is for:

- **a link known to be poor.** A rural radio hop, a consumer line, a destination that rate-limits ICMP: it loses 2 % permanently, nothing is wrong, and a permanently red row teaches everybody to ignore the colour. Raise its thresholds — say warn at 5 %, critical at 15 % — and the row goes back to meaning something;
- **a link that must not degrade.** A transit you pay for, an anchor towards a customer: warn at 0.1 % rather than 0.4, and the graph tells you before anybody calls.

The latency factor works the same way. A path whose median moves with the load — a satellite link, a busy peering — is better watched at 3× than at 1.4×; a stable fibre path is worth watching at 1.2×. In every case a rise of **less than a millisecond raises nothing**, whatever the factor: 40 % more than 0.2 ms is still 0.2 ms, and that rule is not settable because it exists to stop arithmetic from producing alerts nobody can act on.

Thresholds change the **state shown**, not the measurements: history is untouched, and a target you made tolerant can be made strict again with its whole past intact. Alerting follows the same states, so raising a target's thresholds also stops it waking anybody — which is usually the point. To keep a target measured and simply never be woken for it, use *Alerts* in the target list instead.

### Interval and retention, per target

The **interval** is free: anything from 10 seconds to a day. The only rule is
the one that already existed — the burst must fit in 75 % of the interval —
and what a burst costs depends on the protocol. ICMP and DNS send while
earlier packets are still in flight, so theirs is
`packets × spacing + timeout`. TCP, UDP echo, NTP, HTTP and SSH wait for each
answer before sending the next request, so a timeout can be spent on every one
of them and theirs is `(packets − 1) × max(spacing, timeout) + timeout`: ten
packets spaced by 200 ms with a 3 s timeout take 30 s rather than 5 s, and need
an interval to match. The check runs on write, so a target saved before this
distinction was enforced keeps running and is flagged by the advice panel
instead.

A target measured every 30 minutes is handled correctly: the "current" window
used for its status follows its interval instead of being stuck at 15 minutes.

The **retention** can be set per target, in days, in *Keep measurements for*.
Left at 0, the instance tiers apply. Those are a setting of their own, in
*Instance → Storage*, and their defaults are raw passes 48 h, one-minute
buckets one year, five-minute buckets three years, hourly and daily without
limit. A test target has no business keeping ten years of daily aggregates,
and only the operator can decide that. The purge runs every six hours and
covers the raw passes, every rollup tier and the traceroutes of that target.
A target's own limit keeps applying after it is archived. A limit it only
inherits from its category stops at archiving, and needs approval as
described above before it applies to a live target.

### What a target page shows

Notable events — a route change, an incident you declared — appear as a
**dashed mark with a number** on the graph, and are spelled out in a list
under it: date, what happened, and for a route change the AS path before and
after. Writing the path across the plot, as earlier versions did, made the
graph unreadable and told a visitor nothing.

Under the graph, **Route to this target** shows the autonomous systems the
packets crossed on their way there, one box per network. The two ends are
never taken from the traceroute: the first box is **your** AS, from the
instance settings, and the last is the AS announcing the **address actually
probed** — the pinned address, or the last one a measurement used — resolved
from that address. A first hop in private space or a silent last hop would
otherwise drop one of the ends, which is what made the chain look wrong.

When several paths have been observed, the same block becomes a **map**: one
box per autonomous system, arrows for the adjacencies seen over the last 25
traceroutes, the median latency on entering each network, the current path
solid and the earlier ones dashed. It is the view a looking glass gives with
its bgpmap, except every line here was measured from your own probe. A target
whose path never moved keeps the simpler chain.

When the traceroute did not reveal a part of the path, a dashed **unknown**
box says so rather than letting the two ends appear to touch.

Under it, **In global routing (RIPE RIS)** answers a different question: the
prefix covering the target's address, the AS announcing it, how many RIS
collector peers see it, and the networks the collectors see in front of it —
which tells you whether the target is multi-homed, and through whom. The two
blocks are deliberately separate: **a path seen from a collector in Amsterdam
is not your path**, and merging them into one drawing would suggest otherwise.
The RIS view is fetched in the background and cached for a week; it also
supplies the destination AS on a target that has no traceroute yet. The address and
the time of the traceroute the route comes from are stated underneath. It comes from the last traceroute, so it follows the same
rules: nothing for a private target, nothing for a target hiding its address,
and publicly only if you publish traceroutes. A share link carries it, which
is what makes the link useful in a ticket — the other side sees the route
without a word of explanation.

**What a route change actually means, and why only some graphs carry one.**
It is measured, not inferred: the probe records a traceroute towards that
target while it is healthy, and compares it with the previous one. A mark
appears when the **AS path changed** — the packets now cross different
networks on their way there.

Four consequences worth stating, because they are what people get wrong:

- it describes **the path from this probe to this target**, not the state of
  the internet, not the instance, and not another target on the same page;
- it is the **forward path only**. Routing is asymmetric: the return path is
  invisible from here, and it may have changed without any mark, or not
  changed while this one did;
- it compares **AS paths, not addresses**, so an operator balancing traffic
  across parallel links of its own network raises nothing;
- **no mark simply means no change was seen**. A target whose path is stable,
  one whose traceroutes are disabled, or one too recent to have two healthy
  references, carries none. Absence of a mark is not proof of a stable path,
  only of nothing observed;
- **a name answering from several machines raises nothing.** On a pool, or on a name resolved differently at each pass, two reference traceroutes did not go to the same place: the AS path differs because the destination differs, not because anything was rerouted. That is a different server, not a different route, and it is not recorded as one. For the same reason the route map keeps a single address — the one in use, or the pinned one — and says how many traceroutes towards the name's other addresses it left out. Press **Pin** if you want one machine measured and one path drawn.

The event itself says from where to where: this instance's AS, the AS announcing the address actually measured, that address, then the AS path before and after. It is stored against that one target, so it is served only on its page — `/api/v1/events` without a `target` parameter returns instance-wide announcements and no route event at all.


Under the graph, two strips:

- **Last 24 hours**: one block per 30 minutes, green when the target matched
  its baseline, amber when latency or jitter drifted, red on packet loss,
  grey when nothing was measured. It is the same ribbon as on the home page.
- **Whole year**: the full history in miniature. Dragging across it zooms the
  graph above on a period; a double-click comes back. Both carry that
  explanation on the page, so a visitor does not have to guess.

### What the about page says about your instance

*About* carries two blocks describing the instance itself, filled automatically.

**Probe network**: the reverse name of the address your packets leave with, the network that address belongs to, the address family, the AS number and the name of the operator announcing it, with links to PeeringDB and RIPEstat. A measurement with no stated origin is of little use to whoever reads it, and those two links let a reader check the claim instead of taking it.

**Platform**: processor, memory, version, uptime, system. A burst of twenty packets is not the same work on two cores as on thirty-two, and somebody comparing your figures with his own deserves to know.

**The address is not published.** The reverse name and the network situate the probe; the address itself is masked exactly as a target's is. Behind NAT the page says so rather than showing a local address that would mean nothing to anybody. Nothing is fetched while a visitor waits: the source address comes from a route lookup that sends no packet, and the reverse lookup and the AS attribution are refreshed in the background.

### What the public pages show

The public navigation adapts on its own: **Federation** and **Pairing**
appear only when federation is enabled, and **Host network** only once an AS
number is set. An instance that just watches a few targets shows two tabs,
not five, without a single setting to tick.

To publish fewer still, untick a page under *Instance → Publisher page →
Public pages*: **Federation**, **Host network** and **Pairing** can each be
hidden. A hidden page leaves the menu, the links of the other pages and the
sitemap, and its address answers 404. Hiding is presentation, not policy: the
federation and pairing APIs other instances call keep answering, so hiding
*Pairing* does not break a pairing in progress, and hiding *Federation* does
not stop federating — `federation.enabled` in the configuration file does.
*Home* and *About* cannot be hidden: *About* is where visitors find who runs
the instance and how to reach you.

The **order of the categories** in the back-office is the order of the
sections on the public page: the arrows next to each category move it.

A public target can **keep its address private**: tick *Hide the address on
the public page* in its settings. The graph, the title and the status stay
public; the host, the port, the pinned address and the target's traceroutes
are not served publicly at all — not on the page, not in the API, not in the
indexed description. It is what a dashboard given to customers needs.

### Why is there loss on this target?

The target list has a **Why this loss?** button. It reads the shape of the
loss over the last 24 hours — not only how much — and says which of the three
usual causes it is:

| Verdict | What the data looks like | What to do |
|---|---|---|
| **clean** | no loss at all | nothing |
| **rate limiting** | one or two packets per burst, never a whole one, over many bursts | a gentler burst is offered, applied in one click |
| **real outages** | whole passes lost | nothing: that is a real measurement, and tuning would hide it |
| **scattered loss** | several packets at once, spread out | keep it: it describes the path |

A burst that nearly fills its interval is flagged too, whatever the loss.

Nothing is applied on its own. Changing the packet count changes the
resolution of the loss figure — with 20 packets one lost packet reads as 5 %
— and changing the interval changes the shape of the history, which is what a
one-year graph is for. So the instance names what it sees and offers the
change; the decision stays yours and is recorded in the audit log.

### A single target never answers

The back-office shows the reason under the target's name. The three usual
ones:

- **`cannot resolve …`** — the name has no address in the requested family.
  A target forced to IPv6 whose name has only an A record fails here; set the
  family back to *auto*.
- **`IPv6 is not available on this probe`** — the host has no IPv6
  connectivity, or the probe could not open an ICMPv6 socket. Check with
  `ping -6 2606:4700:4700::1111` on the server itself.
- **`no reply to N ICMP echo requests sent to …`** — the packets left and
  nothing came back. The message gives the address actually probed, which
  matters for a name. Note that versions up to 0.2.2 also reported this
  against targets that *did* answer, when their replies did not echo our
  payload; 0.2.3 fixes that.

For that last one, before suspecting smokestack, compare with the same
pattern rather than with a plain `ping`:

```sh
ping -c 20 -i 0.2 <address>     # what smokestack does: a burst
ping -c 3 <address>             # what a person usually does
```

If the burst shows loss and the three-packet test does not, the destination
is **rate-limiting ICMP** — many home routers, CPE and ONT answer only a few
echo requests per second. Lower the target to 10 packets spaced by 300 ms;
the measurement stays just as useful.

Two more cases worth knowing:

- **Rotating names**, such as `fr.pool.ntp.org`, resolve to a different
  server every few minutes, and many of those servers do not answer ICMP.
  The graph then mixes several machines, and each pass towards a silent one
  shows up as a lost pass: with a 5-minute interval, two silent servers out
  of three give the famous "66.7 % loss" that means nothing.

  The **public page says so too**: a target whose name answered from several
  addresses carries a notice above its figures, explaining that each pass
  measures whichever server DNS returned, that those servers may sit in
  different places and carry different loads, and that one ignoring ICMP
  shows up as loss. A visitor therefore knows what the median and the loss
  actually describe. The same sentence goes into the page description read by
  search engines.

  Only the **number** of addresses is public, never the list: those addresses
  describe the inside of somebody else's service, and there can be dozens.
  The list stays in the back-office, where it is what the operator needs to
  pick one to pin.

  The back-office detects it: a target whose name answered from several
  addresses in the last 24 hours carries a notice and a **Pin** button, which
  freezes the address actually measured. Once pinned, the public page says it
  is measured at a fixed address instead. The name stays on the page, the
  measurement becomes comparable over time. **Unpin** goes back to resolving
  the name at every pass. The pinned address is also a field of the target
  form, and `pin_ip` in the API.
- **A name with both A and AAAA records** is probed in IPv4 when the family is
  *auto*. Create two targets, one per family, to compare the two stacks.

## 9. Uninstalling

```sh
sudo sh install.sh --uninstall           # keeps /etc/smokestack and /var/lib/smokestack
sudo sh install.sh --uninstall --purge   # removes everything, including measurements
```

## 10. Probe isolation and performance

A latency probe must measure the network, not the load of the server it
runs on. smokestack runs the probe as **a separate process** by default:

| | `smokestack` (web service) | `smokestack-probe` (probe) |
|---|---|---|
| Role | Web interface, API, database, archive | Sends probes, timestamps replies |
| Raw sockets | **no** (`CAP_NET_BIND_SERVICE` only) | `CAP_NET_RAW` only |
| CPU priority | `Nice=5`, `CPUWeight=50` | `Nice=-5`, `CPUWeight=1000` |
| Talks to | the database | the web service, over a Unix socket |

Design points:

- **Kernel timestamps.** ICMP replies are timestamped by the kernel on
  arrival (`SO_TIMESTAMPNS`); TCP handshakes are read from `TCP_INFO`. The
  process's own scheduling delay never adds to a measured round-trip time.
- **The probe never waits.** It reads targets from memory and hands results
  to a non-blocking queue; a single writer stores them in batches on a
  dedicated database connection, separate from the pool serving web reads.
- **Resilient.** If the web service restarts (update, crash), the probe keeps
  measuring and buffers results in memory (up to ~1 h for 1,000 targets).
  After an update, the probe restarts itself on the new version.
- **Fast pages.** The home page overview is computed in the background every
  30 s and served pre-compressed; the target tree and time series are cached;
  responses are gzip-compressed; the API is rate-limited to 20 requests/s per
  client IP (bursts of 80); heavy reads are queued rather than piling up.

### Measured effect

Benchmark on **one CPU core**, 300 targets with history, 8 web clients
saturating the CPU, and 5 loopback targets whose true round-trip time is
about 0.03 ms (any excess comes from the software, not the network):

| Loopback RTT under web load | Before | Embedded probe | Isolated probe (default) |
|---|---|---|---|
| Median | 1.708 ms | 0.017–0.024 ms | **0.016 ms** |
| p95 | 2.467 ms | 0.15–0.17 ms | **0.020 ms** |
| Worst | 50.5 ms | 3–7 ms | **0.041 ms** |
| API p95 | 9–12 ms | 10–15 ms | **9–14 ms** |

The embedded mode (`--embedded`) is still far better than before, but keeps
millisecond-level outliers under heavy load because the send time is taken
in user space. Prefer the default isolated mode for public measurements.

To switch an existing installation, set `"mode": "external"` in the
`probe` section of `/etc/smokestack/config.json` and re-run the installer.

## 11. IPv6 and traceroutes

**IPv6.** Each target has an address family: *auto* (a literal address decides,
a name tries IPv4 then IPv6), *IPv4 only* or *IPv6 only*. To follow a
destination over both families, create two targets with the same host. The
host needs IPv6 connectivity; without it, the probe logs `IPv6 unavailable`
and keeps running on IPv4.

**Traceroute on anomalies.** After each pass, the probe compares loss and
median with the target's own moving baseline. When a target leaves it (loss
above 3 %, or median above 1.4 × baseline and at least 1 ms more), the probe
runs an ICMP traceroute and stores it. Safeguards: at most one anomaly
traceroute every 15 minutes per target, 30 per hour in total, one at a time,
on dedicated sockets so the other measurements are not disturbed. A reference
path is also recorded once a day while each target is healthy, and the
back-office (*Monitoring → Traceroutes*) highlights the routers that changed
or stopped answering compared with it. Hops are enriched with reverse DNS and
origin AS (Team Cymru DNS service).

**Hops over time.** The traceroutes screen draws the hop count of each
traceroute over 30 days, one point per traceroute: blue when the destination
was reached, amber when it was not, red for a traceroute taken during an
anomaly, and the AS path on hover. A step from 5 to 8 hops is a topology
change you can see at a glance.

**Topology changes.** Each healthy path is compared with the previous one.
When the **AS path** changes — a transit provider decommissioning a peering,
a route moving to another upstream — an event is recorded, shown on the
graphs and written to the log, **without alerting anyone**: nothing is broken.
Addresses are deliberately not compared, since two parallel links of the same
operator differ by address but not by AS path. If such a change is followed by
a real degradation, the alert mentions it first: it is very likely the cause.

A target you watch closely can take its reference more often than the
instance default of 24 hours — every 4 hours for a transit path, say — in
*Reference traceroute every* in its settings.

Traceroutes are **not public by default**, since hops reveal the inside of your
network; enable them in *Instance → Publisher page*.

```json
"probe": {
  "mode": "external",
  "traceroute": { "disabled": false, "max_hops": 30, "reference_hours": 24, "per_hour": 30 }
}
```

Firewall: the probe must receive ICMP *Time Exceeded* and *Destination
Unreachable* messages (a stateful firewall lets them through as related
traffic), and resolve DNS for the hop enrichment.

## 12. Container image (tests)

An image is published with every release:
`ghcr.io/nkglfr/smokestack:latest`.

> **Read this first.** A container is fine to try smokestack out or if you
> already run everything in containers. For **published measurements, prefer
> the native install**: containers add layers that end up in the numbers.
>
> - **Use the host network** (`network_mode: host`). With Docker's default
>   bridge, every probe crosses a virtual bridge and NAT: tens of
>   microseconds of extra delay, jitter under load, a first traceroute hop
>   that is the Docker bridge instead of your router, and no IPv6 (bridge
>   networks have it off by default).
> - **On macOS and Windows**, Docker runs containers inside a virtual
>   machine: you would measure that machine, not your network. Fine to see
>   the interface, useless for real measurements.
> - **No in-place updates**: the image is immutable, so signed updates and
>   the automatic rollback do not apply. You update by pulling a new image.
> - The native install also gives hardened systemd units and a probe process
>   that is isolated and prioritised on the CPU.

```sh
curl -fsSLO https://raw.githubusercontent.com/nkglfr/smokestack/main/docker-compose.yml
docker compose up -d
docker compose logs | grep "setup code"     # to create the first account
```

Or without compose:

```sh
docker run -d --name smokestack \
  --network host --cap-add NET_RAW \
  -e SMOKESTACK_LISTEN_IP=127.0.0.1 -e SMOKESTACK_LISTEN_PORT=8080 \
  -v smokestack-data:/var/lib/smokestack \
  ghcr.io/nkglfr/smokestack:latest
```

| | |
|---|---|
| Configuration and data | in the `smokestack-data` volume, `/var/lib/smokestack` |
| Listen address | `SMOKESTACK_LISTEN_IP` and `SMOKESTACK_LISTEN_PORT` |
| ICMP | needs `--cap-add NET_RAW`; the image carries the capability on the binary and runs as a normal user |
| First account | `docker compose exec smokestack smokestack user add -config /var/lib/smokestack/config.json -email you@example.net` |
| Update | `docker compose pull && docker compose up -d` |
| Command line | `docker compose exec smokestack smokestack languages` |

The image is built and self-tested on every commit by the CI, and published
for amd64 and arm64 with each release.

### The service warns by itself

Started in a container, smokestack detects it and says what is degraded,
in its log at start and as a banner on the back-office dashboard:

- **with the host network**: measurements are as accurate as a native
  install, but in-place signed updates and the automatic rollback are gone;
- **behind Docker's bridge**: every probe crosses a NAT, traceroutes start
  with the bridge, IPv6 is usually off — restart with `--network host`.

So an operator who inherits an instance can tell how it is running without
digging through the deployment.

---

## 13. Federation: what protects what

Federation links instances run by different operators, so everything that
crosses it is treated as hostile input. This section says what each rule
actually buys, because an operator answering to his own security team needs
more than "it is signed".

### Before any of it works: your own address

Pairing announces where to reach you, so an instance with no address of its
own cannot pair. Two settings are required on **your** side before you ask
anybody, both in the *Publisher* page of the back-office:

- **Address of this instance** — the public address a peer uses to reach it
  back. It is not the same field as **Website**, which is your own site and
  may be a different domain.
- **your AS number**.

`install.sh` also writes the address into `federation.base_url` from
`--public-url`, and **the file wins where both are set**: pin it there if you
do not want it changed from the interface, and leave it out to manage it from
the back-office, which needs no restart.

An install done without `--public-url` leaves the file empty, which is why
the back-office field exists. Each setting is refused with a message naming
it. If a peer's instance answers `HTTP 400: incomplete request: url is
missing`, that is the address empty on the side that **sent** the request,
not a fault at the other end.

### Pairing: who you are is not what you claim

Signing a pairing request with the key it carries proves only that the
sender holds that key. Two more things are required:

- **the announced URL must back the claim.** smokestack fetches
  `<announced URL>/api/v1/fed/profile` and refuses the request unless that
  instance publishes the same key *and* the same AS number. Claiming to be
  a well-known network while pointing at your own server no longer works;
- **the fingerprint must be typed in.** Accepting a request requires the
  administrator to enter the fingerprint as the other operator gave it to
  him — by phone, on a peering list, at an exchange. Nothing is approved on
  the strength of what arrived over the network alone.

A peer that is already approved **cannot have its key replaced** by a new
pairing request: that is how an attacker would take a known network's place
while keeping the `trusted` state. A genuine key rotation goes through
**Rotate key** next to the peer, which asks for the new fingerprint.

### Signed requests

Every inter-instance request carries the AS number, a timestamp, a nonce
and an Ed25519 signature over `version | method | audience | path |
timestamp | nonce | SHA-256(body)`.

- the **audience** is the recipient's AS number, so a request signed for
  one instance is refused by every other;
- the **nonce** is recorded *after* the signature is verified, and keyed by
  AS, so an unauthenticated flood cannot fill the cache nor burn a peer's
  nonce in advance; the cache is bounded;
- the timestamp window is five minutes either way.

**This changes the signed format.** Both sides of a pairing must run this
version or later; an older peer's requests are refused with
`request not addressed to this instance`. Update both instances, then
re-check the peer list.

### Nothing a peer says is taken at face value

| What arrives | What is done with it |
|---|---|
| Measurements (`/fed/report`) | Only the sender's own AS, only towards a member, window never in the future, values clamped, batch bounded |
| Incidents (`/fed/incident`) | Identifier format checked; the accused AS must be a member; the target must be a public address; the opening date, the notice delay, the severity, the acknowledgement and the closure are all decided locally |
| Free text | Flattened to one bounded printable line — no line break reaches a mail header, no unbounded string reaches a page |
| Acknowledgements (`/fed/ack`) | Only the accused AS, only once, note bounded |
| Anchors | Must be public unicast addresses, at most eight; one that the peer's own AS does not announce is measured but flagged in the log |
| Peer URL | Scheme and host validated at ingest, and validated again before it becomes a link, so a `javascript:` URL can neither be stored nor clicked |

On the **public** incident feed, only this instance's own wording is
published. Another observer's text is replaced by a sentence built here
from its figures, so nothing written elsewhere appears under your name.

### Before a NOC is emailed

Four conditions, all of them:

1. the incident is still open and unacknowledged;
2. the notice delay (5 min) has passed;
3. at least three independent observers corroborate it;
4. **this instance is one of them.**

The fourth is what stops a group of colluding peers from making your SMTP
server mail somebody's NOC. You never relay an accusation you have not
measured yourself.

Recipient and sender addresses are validated before the message is handed
to SMTP, and the subject cannot carry extra headers.

### Double-check: measuring on a peer's behalf

The double-check asks a peer's machine to measure something for you, which is a different kind of request from everything else here. Unguarded it is a measurement relay: a way to make somebody else's machine probe a third party, and to launder the origin of that probing behind their AS number. Three guards, and none of them is sufficient alone.

1. **Consent in advance, per peer.** A request is refused outright unless you have granted that peer the right, in *Double-check with peers*. Pairing is not a grant: pairing is agreeing to exchange anchor measurements. A grant is one-directional — granting a peer does not grant you — and revoking it takes effect on the next request **and** stops whatever that peer has running, because a revocation that left running checks in place would be a revocation in name only. A grant can only name a peer that is already approved: an AS number is declared and never proved, so granting a stranger would grant whoever turns up with that number.
2. **The address must already be a public target on the requesting instance.** Verified by reading that instance's own public API, not taken on trust. This is the only one of the three that constrains *what* can be probed rather than merely how much: a peer can only ever ask for a second opinion on something it already publishes under its own name. The cost is real and accepted — a **private target cannot be double-checked**. Covering private targets would need a target list pre-registered between the two peers, not a relaxation of this rule.
3. **Caps, per peer.** Duration (15 min by default, 60 max), concurrent checks (3 by default, 10 max), checks per rolling day (20 by default, 50 max), and an interval floor of 30 s — nothing measured for somebody else runs faster than you measure for yourself. A grant may lower these, never raise them: if an operator grants more than the instance is willing to do, it is his own instance that refuses. Every refusal names the cap it hit, so a peer can tell a limit from a fault.

The address itself is hostile input, so it is resolved and **every** resolved address must be public unicast — a name answering with one public and one private address is refused, not partly accepted.

What the measurements become, on the measuring side:

- a **temporary target**, private, alerts off, absent from the tree and therefore from every public page;
- its passes are **diverted before the write path reaches `samples`**, into a table of their own. They never enter the rollup cascade, the availability figures, the fault counts or the history. They are not your data about your network;
- the temporary target and every pass it produced are **deleted when the window closes**;
- it is **listed in your back-office** throughout, with the AS that asked and the address, because consent given in advance must not mean invisible: you answer for what your instance measures.

What goes back is a summary — passes, silent passes, median, p95 — and not the individual passes: a summary is enough to learn whether the target answers, and harder to repurpose.

On the requesting side the corroboration is **back-office only by default**. Publishing it on the target's public page is a switch, off when shipped, because it publishes a fact about a third party's reachability as measured by an operator who never agreed to have it published. Even with the switch on, the check identifier, the peer URL and the raw passes are never published.

Asking automatically when an incident opens is on by default. That is deliberate rather than careless: a request is refused unless a peer granted it in advance, so the switch cannot cause anything a peer has not consented to — it only decides whether the answer arrives during the incident or only if somebody thinks to click. A target that flaps is not asked about twice in the same hour, so it cannot spend a peer's daily allowance.

### Outbound requests

All federation traffic goes through a client that refuses to connect to a
non-public address — checked after DNS resolution, so a name that points at
`127.0.0.1` or `169.254.169.254`, or one that changes between check and
connect, is stopped. Redirects are not followed. That closes the SSRF that
a peer-controlled URL would otherwise offer.

### What is still out of scope

- **AS ownership is not proved.** An instance declares its own AS number;
  the fingerprint comparison and, optionally, the anchors being announced
  by that AS are what tie it to a real network. Compare the fingerprint
  with someone you already know.
- **Return paths are invisible.** A federated observation says packets were
  lost on the way there, nothing more. The alert mail says so.
- **A peer you approved can still lie about its own measurements.** It
  cannot speak for anyone else, cannot name a non-member, and cannot get a
  NOC mailed without you measuring the same thing — but within its own
  numbers, trust is what approving it meant.

---

## 14. Probes on other machines

An instance measures from wherever it runs. One probe means one point of view:
a loss of packets looks the same whether the target is down or the path from
that single machine is. Putting probes elsewhere — another site, another city,
another AS — is what tells the two apart.

A remote probe speaks the same protocol as the local one, over HTTPS instead
of a Unix socket, and authenticates with a token issued for it.

### Enrolling the probe

On the **instance**, in *Instance → Probes*, add a probe and issue its token.
Or from the command line:

```sh
smokestack probe add -slug lyon-1 -name "Lyon" -location "Lyon, FR" -token
```

The token is printed once. Only its hash is stored, so it cannot be recovered
afterwards — copy it now. Rotating issues a new one and the old one stops
working immediately; revoking withdraws it without a replacement.

`probe token` writes the token to standard output alone on its line and every
word of prose to standard error, so this captures the token and nothing else:

```sh
smokestack probe token -slug lyon-1 > /run/secrets/lyon-1.token
```

### Installing the probe

On the **other machine**:

```sh
curl -fsSLO https://github.com/nkglfr/smokestack/releases/latest/download/install.sh
sudo sh install.sh --probe-only --server https://latency.example.net --token THE-TOKEN
```

That installs the probe and nothing else: no web service, no database, no
admin account, one systemd unit. The machine needs outbound HTTPS to the
instance and `CAP_NET_RAW` for ICMP, which the unit grants.

The URL must be `https`. The token travels on every request and the target
list comes back on the same connection, so the probe refuses to start on
plain http rather than warning in a log nobody reads.

Re-running the installer on that machine keeps it a probe. It reads what the
machine is from its configuration rather than from the command line, so an
upgrade run without `--probe-only` does not install a web service beside a
probe that never asked for one.

### Giving it something to measure

**A newly enrolled probe measures nothing.** That is deliberate: a probe that
measured everything the moment it existed would be a decision nobody made.

In *Instance → Probes*, open *Targets* on the probe's line and tick what it
should measure, or turn on *Measure every target* for the ordinary case — that
one also covers targets added later, which an explicit list does not. From the
command line:

```sh
smokestack probe targets -slug lyon-1 -all
smokestack probe targets -slug lyon-1 -targets 3,7,12
```

A probe sees and writes only what it was assigned. A measurement naming any
other target is refused rather than quietly filed.

### Choosing which probe decides a target

Several probes measuring one target produce several opinions, and something
has to say which one the target's status follows. That is its **primary
probe**, chosen in the target's own form under *Measured from*, among the
probes assigned to it. Left unset, it is the instance's own probe, which is
what every target has until you say otherwise.

The primary also receives the traceroute and immediate-check requests made for
that target, so an anomaly is traced from the vantage point it was seen from.

Under it, *If it is silent, fall back to* names the probes that stand in while
the primary says nothing. The first one still reporting takes over, and the
primary takes its targets back once it has been reporting again for ten
minutes. That delay is deliberate: coming back costs more than going away, so
a probe flapping on a bad link cannot hand a target to and fro every few
minutes.

If the primary and every fallback are silent, the target stays with its
primary and its incident stays open. Nobody is measuring it, which is the
honest answer, and the probe's own alert says why.

### What a probe token grants

**A probe token is a read credential for the targets that probe is assigned**,
including private ones, because a probe has to know what to measure. Enrolling
a probe therefore means trusting the machine it runs on with that list.

It grants nothing else: it cannot read measurements, cannot reach the
back-office, and cannot write against a target it was not assigned.

### When a probe goes quiet

A probe that has not reported for five minutes raises an alert, and another
when it comes back. Five minutes is far past the five seconds between two
requests for work, so it means the probe is gone, its token was withdrawn, or
it can no longer reach the instance.

The targets it decides keep their open incidents rather than being announced
as recovered. Missing data is not good news, and a probe that is not answering
is itself worth looking at.

Two probes are never called silent, because their silence says nothing: one
with no target assigned, which has nothing to report, and one that has never
reported at all, which is an enrolment waiting for its machine rather than a
probe that stopped.

### Restarts and outages

A probe holds what it has measured until the instance accepts it. While the
instance is unreachable, what is pending is written to
`/var/lib/smokestack/probe-buffer.json`, at most once a minute, and once more
when the probe is stopped. It is read back at the next start and sent oldest
first, then the file is removed.

So a probe restarted during an outage does not lose its backlog, and an
instance restarted under it loses nothing either.

### Upgrading a probe machine

The same command as anywhere else:

```sh
sudo smokestack update smokestack-X.Y.Z-linux-amd64.zip
```

It restarts `smokestack-probe` itself and says so. Before 0.8.5 it looked for
a `smokestack` unit, which a probe-only machine deliberately does not have,
and printed "restart the service" without naming one — so the probe kept
measuring with the old binary until someone worked out which service was
meant. On a version earlier than that, finish the upgrade by hand:

```sh
sudo systemctl restart smokestack-probe
```

A remote probe does **not** follow the instance's version. It has its own
release tree on its own cadence, so it stays where it is rather than
restarting itself to chase a number it cannot reach. A probe one version
behind the instance keeps working; the probe protocol does not change between
patch releases.

---

## 15. Retention per resolution

Every measurement is stored five times over, at falling resolution: one row
per pass, then per minute, per five minutes, per hour, per day. How long each
of those is kept is an instance setting, in *Instance → Storage*, or from the
command line.

```sh
smokestack retention
# samples=2 days  roll_1m=365 days  roll_5m=1095 days  roll_1h=unlimited  roll_1d=unlimited
```

The defaults are what the instance has always done, so an upgrade changes
nothing until you change it.

### Why you would change it

A single probe writes one row per target per minute. Fifty probes write
fifty, and at twelve hundred targets the 1-minute tier is most of the
database — the great majority of the rows after a year. A year of history
from every vantage point is affordable at one point per hour and not at one
point per minute.

So the setting exists to be asymmetric. Keep the hour and the day for ever,
and keep the minute for a week:

```sh
smokestack retention -samples 2 -roll-1m 7 -roll-5m 90
```

It also goes the other way. An instance with the disk for it can keep the
minute for two years, which the compiled-in year used to forbid.

### What it refuses, and why

**A tier may not be kept for less time than the window that rolls it up.**
The 1-minute tier is rebuilt from the raw samples over the last 2 hours, the
5-minute tier from the minute over 6 hours, the hour from the five minutes
over 3 days, the day from the hour over 3 days. A tier purged before it has
been rolled up loses measurements rather than merely shortening history, so
the floors are one day, one day, three days, three days and one day.

**A coarser tier may not be kept for less time than a finer one.** Not
because anything would vanish — a read only ever falls back to a coarser
resolution, never to a finer one — but because it inverts the point of the
cascade. Every row in the minute tier stands for sixty raw ones, so keeping
the expensive detail longer than the cheap summary is almost always a
transposed pair of numbers, and it costs disk for months before anyone
notices.

A value that breaks either rule is refused and the previous one kept. There
is no half-applied retention, because the damage would be done by the next
purge rather than by the save.

### Two things are deleted, not one

Shortening a tier deletes its old rows at the next purge, within six hours.
That cannot be undone.

It also takes away the only source for rebuilding the tier above it over that
period. `RollupBackfill` is what recovers the long views after a stop, or
after an upgrade from a version where the cascade leaked — it rebuilds a
coarse tier from the fine one. With the minute kept 7 days, the 5-minute tier
can never again be rebuilt beyond 7 days, whatever happens later.

The back-office says both before saving, and counts the rows. The command
line prints the same and saves nothing without `-apply`:

```sh
smokestack retention -roll-1m 7            # shows what it would delete
smokestack retention -roll-1m 7 -apply     # deletes it at the next purge
```

### The per-target setting is unchanged

*Keep measurements for* on a target still cuts every tier for that target at
the same date, and still applies on top of these. A target asking for 30 days
keeps 30 days at every resolution, whatever the instance keeps.

On a category, the same setting only applies once it has been previewed and
approved, target by target as they join; see *Parameters on a category,
inherited by its targets* in §8. Until then the category's targets follow the
instance tiers.
