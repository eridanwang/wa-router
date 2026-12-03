# WA Router

WA Router turns one domain into many WhatsApp rotation links. Each site gets its own path, such as `https://example.com/web1`, its own WhatsApp numbers and its own preset message, and one admin panel manages every site. It is one Go program with SQLite built in; deployment is covered in [DEPLOY.md](DEPLOY.md).

What it does:

- Sends each new visitor to one of the site's numbers by strict weighted round-robin, and keeps returning visitors on the same number.
- Pre-fills the WhatsApp chat from text written in the link itself (`/web1/Hi`) or from the site's preset message.
- Skips numbers that are paused or outside their daily working hours.
- Counts every human click and reports it by day, hour, number, country, device, opening app, channel tag and referring site.

The admin panel is in Chinese; this document, the deployment guide, logs and command-line output are in English.

## Getting it

Static binaries for Linux on x86-64 and ARM64, with their SHA-256 checksums, are on the [releases page](https://github.com/eridanwang/wa-router/releases). To build it yourself, run `go install github.com/eridanwang/wa-router@latest` with Go 1.27 or newer, or use `build.sh` (below), which needs only Docker.

## Writing links

A link is `https://<domain>/<slug>[/<message>][?src=<tag>]`. Only the slug is required.

| Link | Chat opens with | Channel tag |
| --- | --- | --- |
| `example.com/web1` | the site's preset message, or nothing | none |
| `example.com/web1/Hi%20there` | `Hi there` | none |
| `example.com/web1/How%20much%3F` | `How much?` | none |
| `example.com/web1/How much?` | `How much` (the `?` starts the query string) | none |
| `example.com/web1/1+1%3D2` | `1+1=2` | none |
| `example.com/web1/50%25%20off` | `50% off` | none |
| `example.com/web1/Bonjour%20%C3%A0%20vous` | `Bonjour à vous` | none |
| `example.com/web1/Hi%0AIs%20it%20available%3F` | `Hi` and, on a new line, `Is it available?` | none |
| `example.com/web1/Hi?src=fb_ad1` | `Hi` | `fb_ad1` |

The easiest way to get a correct link is the generator on each site's page in the admin panel: type the message (Enter makes a new line), optionally a channel tag, and copy the result. It encodes everything for you and warns when a link passes 2,000 characters, which some ad platforms and proxies cut off.

### Rules for writing them by hand

- **Slug**: 1–32 characters from `a–z`, `0–9`, `-` and `_`, starting with a letter or digit. It matches case-insensitively (`/Web1` reaches `web1`).
- **Message**: everything after `/<slug>/`, decoded once.
  - A space is `%20`. A `+` stays a plus sign.
  - Always write `#` as `%23`, `?` as `%3F` and `%` as `%25`. An unencoded `#` or `?` cuts the message short; a `%` that is not followed by two hexadecimal digits makes the whole link fail.
  - A line break is `%0A`. Other control characters are removed.
  - Chinese, accented letters and emoji are written as UTF-8 percent codes (`%E4%BD%A0` for 你). The generator does this.
  - A `/` inside the message is kept (`/web1/Hi/there` gives `Hi/there`); slashes at the end are dropped unless written as `%2F`.
  - Text beyond 1,000 characters is cut. A message that would take more than 3,000 characters once encoded (about 330 Chinese characters) is shortened, so the redirect stays small enough for the web server in front.
- **Which message is used**: the message in the link; otherwise the site's preset message; otherwise the chat opens empty.
- **Channel tag** (`?src=`): 1–32 characters from `A–Z a–z 0–9 _ . -`, stored in lowercase; other characters are removed. Every other query parameter, such as `fbclid`, is ignored.

## How visitors are routed

1. A new visitor goes to the next number of the site's rotation. Weights 2 and 1 give A, B, A, A, B, A: the smooth weighted round-robin Nginx uses for upstream weights. Only numbers that are enabled and inside their working hours take part.
2. The browser remembers its number for the memory days (30 by default, 1–400 in Settings), counted from its last click, in a signed cookie per site. A returning visitor goes back to that number.
3. When the remembered number is paused, deleted or off duty, the visitor is reassigned to an available number and remembered there.
4. When no number is available, or the site is switched off, the visitor goes to the site's fallback URL, or sees a built-in English page ("No one is available right now") with status 503.

Working hours are one daily window per number, in the configured timezone, and may cross midnight (21:00–03:00). Leaving both times empty means all day. "Reset visitor memory" on a site's page makes every visitor of that site count as new on their next click.

Crawlers, link-preview fetchers (WhatsApp, Facebook, Telegram, Slack and others), prefetches, HTTP libraries and requests that are not GET are redirected too, but they are not counted and do not move the rotation. The in-app browsers of Facebook, Instagram, TikTok and similar apps count as people.

## Statistics

Every counted click is written to a click log kept for 90 days and added to hourly aggregates kept forever; the charts read only the aggregates.

- **Click kinds**: New (no valid memory), Returning, Reassigned, Unavailable (no number available).
- **Breakdowns**: country (from Cloudflare, recorded for requests that carry the origin secret header; see DEPLOY.md, step 5), device (Android, iOS, desktop, other), opening app (Facebook, Instagram, Messenger, TikTok, Snapchat, other app, browser), channel tag, referring site, hour of day.
- **Not counted**: automated requests; clicks over the limits (200 per IP per 10 minutes, IPv6 counted per /64, and 30,000 across the system per 10 minutes, both changeable with flags); clicks from the admin's own browser. A person over a limit is still sent to the next number in the rotation and remembered as usual; only the counting stops. The admin's clicks still appear in the latest-clicks list, marked 测试 (test).
- Per site and day, at most 200 different channel tags and 200 referring sites are kept by name; later new ones count as "other". This limits what one day can add, but the hourly figures are kept forever, so `main.db` keeps growing with traffic and with the variety of tags and referrers: a site with 5 numbers, 26,000 clicks a day and many different tags adds about 1 GB a year. [DEPLOY.md](DEPLOY.md#disk-space) has the figures for sizing a server.

What a link router cannot see: whether the visitor then sends a message; that a visitor who clears cookies or switches from an app's built-in browser to the phone's browser is the same person; where a click came from when the browser sends no referrer. Typed or bookmarked links, QR codes, links opened from apps such as WhatsApp or Telegram, most email, and links on pages that withhold the referrer (`rel="noreferrer"` or a `no-referrer` policy) all count as direct visits (直接访问). A channel tag on each published link names its source in every case. Ad platforms count clicks differently, so their numbers will not match exactly.

## Admin panel

The panel lives under a random secret path, such as `https://example.com/a-7k2m9q4x`, printed in the log at first start. Its screens:

- **统计 (Statistics)**: period (today, yesterday, last 7 or 30 days, custom range), site and number filters; the site-to-number diagram; totals by click kind compared with the period before; daily trend; hourly distribution; country, opening app, channel tag, device and referring site; per-number totals; the latest 100 clicks.
- **网站 (Sites)**: every site with its link, its numbers and today's clicks; create a site.
- **Site page**: switch the site on or off, edit its numbers and working hours, pause or delete numbers, the link generator, name, slug, preset message and fallback URL, reset visitor memory, delete the site.
- **设置 (Settings)**: link domain, timezone and memory days, admin path, origin protection and its secret (a new one can be generated while protection is off), password and sign-out of other devices, system status (database sizes, free disk space, last backup, write errors and dropped clicks since start, version).

Deleted sites and numbers keep their names in the statistics; their slugs and phone numbers can be reused.

## Command line

```
wa-router [flags]
wa-router reset-admin -data <dir>
```

| Flag | Default | Purpose |
| --- | --- | --- |
| `-addr` | `127.0.0.1:8090` | Listen address |
| `-data` | `./data` | Data directory |
| `-limit-ip` | `200` | Counted clicks per IP (IPv6: per /64) per 10 minutes |
| `-limit-total` | `30000` | Counted clicks across the system per 10 minutes |
| `-allow-unprotected` | off | Ignore origin protection until restarted without the flag |
| `-dev` | off | Local testing only: cookies without `Secure`, origin check off |
| `-version` | | Print the version and exit |

`reset-admin` clears the admin password, signs every session out and prints the admin path with a new setup token. Stop the running program first; the steps are in [DEPLOY.md](DEPLOY.md#lost-password-or-admin-path).

The data directory holds `main.db` (settings, sites, numbers and the permanent statistics), `clicks.db` (the 90-day click log), `backups/` (a copy of `main.db` made every day at 04:00, newest seven kept), `setup.txt` (only until the first password is set) and `.lock`. The program refuses to start when another copy is using the same directory, or when the directory belongs to another user.

## Building and testing

Everything builds inside the official Go Docker image, so the machine needs Docker but no Go installation.

```sh
./build.sh test               # go vet, then the unit and integration tests
./build.sh load               # load smoke test: 1,000 requests per second for 60 seconds
./build.sh release 1.0.0      # dist/wa-router-linux-amd64, dist/wa-router-linux-arm64, dist/SHA256SUMS
```

`build.sh test` uses Go's race detector where the kernel supports it. On ARM64 kernels with 47-bit addresses, such as the Raspberry Pi 5 kernel with 16K pages, the detector cannot start, and the script says so and runs the tests without it.

On GitHub, every push and pull request runs `go vet` and the tests with the race detector (`.github/workflows/test.yml`).

The only third-party dependency is `modernc.org/sqlite`, a SQLite driver written in Go, so the binaries are static (`CGO_ENABLED=0`) and run on any Linux of their architecture.

## Source layout

| File | Contents |
| --- | --- |
| `main.go` | flags, startup, data directory checks and lock, routing, graceful shutdown, `reset-admin` |
| `store.go` | SQLite connections, schema migrations, settings, sites and numbers |
| `snapshot.go` | the immutable configuration the request handlers read |
| `link.go` | the link handler: parse, decide, redirect |
| `rotation.go` | smooth weighted round-robin and working hours |
| `classify.go` | automated-request detection, device, app, referrer, channel tag, client address |
| `memory.go` | signed visitor memory cookies and random values |
| `limits.go` | counting limits and sign-in lockout |
| `clicks.go` | click queue, batch writer, aggregates, caps on tags and referrers |
| `jobs.go` | daily pruning and backups |
| `admin.go` | admin routes, setup, sign-in, sessions, CSRF, sites, numbers, settings |
| `stats.go` | statistics queries and the data behind each chart |
| `charts.go` | the site-to-number cord diagrams |
| `web/` | page templates, the stylesheet, the one script and the IBM Plex Sans font (SIL Open Font License, `web/static/fonts/OFL.txt`) |
| `*_test.go` | unit, integration and load tests |
| `build.sh` | Docker-based tests and release builds |

## License

MIT; see [LICENSE](LICENSE). The embedded IBM Plex Sans font is licensed under the SIL Open Font License 1.1 (`web/static/fonts/OFL.txt`).
