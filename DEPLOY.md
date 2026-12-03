# Deploying WA Router

This guide puts WA Router on a Linux server managed with the BaoTa panel (aaPanel), behind Cloudflare. Follow the steps in order. What the program does and how links are written is in [README.md](README.md).

## Before you start

- A Linux server, x86-64 or ARM64, with BaoTa and its Nginx installed.
- The domain's DNS hosted on Cloudflare.
- The binary that matches the server, from the [releases page](https://github.com/eridanwang/wa-router/releases). Run `uname -m` on the server: `x86_64` needs `wa-router-linux-amd64`, `aarch64` needs `wa-router-linux-arm64`. Compare `sha256sum <file>` with the line for that file in `SHA256SUMS`.

## 1. Upload

1. Create the directory `/www/wwwroot/wa-router/` and upload the binary into it, renamed to `wa-router`.
2. In the BaoTa terminal, run:

   ```sh
   chmod 755 /www/wwwroot/wa-router/wa-router
   chown -R www:www /www/wwwroot/wa-router
   ```

The program creates its data directory, `/www/wwwroot/wa-router/data`, on first start.

## 2. Add the Go project

In BaoTa: **Website → Go Project → Add project**.

| Field | Value |
| --- | --- |
| Executable file | `/www/wwwroot/wa-router/wa-router` |
| Project name | `wa_router` (the panel accepts only letters, digits and underscores) |
| Project port | `8090`, or any free local port; it must match `-addr` below |
| Release port | Off, so the port stays closed to the internet |
| Execution command | `/www/wwwroot/wa-router/wa-router -addr 127.0.0.1:8090 -data /www/wwwroot/wa-router/data` |
| Run user | `www`, the owner of the project directory |
| Domain | the link domain, for example `example.com` |

These are the fields [aaPanel's Go Project documentation](https://www.aapanel.com/docs/Function/go.html) lists. That documentation does not say which run users the panel offers, nor whether it restarts a project that crashed; the go-live checklist below tests the second.

The run user must own the data directory: the program refuses to start otherwise and prints the `sudo -u <owner>` command to use. If the panel offers only `root` as run user, run `chown -R root:root /www/wwwroot/wa-router` instead of the `www` ownership above.

## 3. Domain mapping and certificate

1. In the project's domain manager, confirm the domain. In **Mapping**, enable external network mapping, so the panel's Nginx forwards the domain to the project port.
2. In Cloudflare, create an Origin CA certificate for the domain under **SSL/TLS → Origin Server**. Cloudflare sends no expiry notification, so note the expiry date ([Origin CA](https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/)).
3. Paste the certificate and its private key into the project's SSL screen.

A Let's Encrypt certificate issued on the project's SSL screen works too. Choose DNS verification with the Cloudflare DNS API, so the panel can renew the certificate on its own. Let's Encrypt certificates are valid for a few months at most, and once step 5 sets Full (strict), an expired certificate makes Cloudflare answer 526 for every link.

## 4. First sign-in

1. Start the project and open its log. Two lines carry what you need:

   ```
   Admin path: /a-7k2m9q4x
   Setup token: K4QX-7MRN-PW2D
   ```

   The same lines are in `/www/wwwroot/wa-router/data/setup.txt`.
2. Open `https://<domain><admin path>`, enter the setup token and choose an admin password of at least 12 characters. The token works once; `setup.txt` is deleted when the password is saved.
3. In **设置 (Settings)**, set the link domain (`https://<domain>`) and the timezone. Bookmark the admin address: it is not shown anywhere public.
4. In **网站 (Sites)**, create the sites, then add each site's WhatsApp numbers on its page.

Publish the links only after step 5. Until the Cloudflare header rule is in place, the program sees Cloudflare's addresses instead of the visitors', so the per-address counting limit and the sign-in lockout apply to addresses that many visitors share: clicks go uncounted, and someone else's failed sign-ins can lock you out.

## 5. Cloudflare settings

- **DNS**: the domain's record is proxied (orange cloud).
- **SSL/TLS**: encryption mode Full (strict). Always Use HTTPS: on, so `http://` addresses are redirected to HTTPS before they reach the server. When other hostnames of the zone need a different mode, keep the zone's mode and give the link domain its own with a Configuration Rule (**Rules → Overview → Create rule → Configuration Rule**, available on the Free plan): match hostname equals the link domain, and set SSL to Strict ([per-hostname encryption mode](https://developers.cloudflare.com/ssl/origin-configuration/ssl-modes/)). Install the origin certificate before the rule takes effect, or the domain answers 526.
- **Origin protection**, so only requests that come through your Cloudflare zone are served and the visitor's country and address can be trusted:
  1. In **设置 → 源站保护**, copy the secret.
  2. In Cloudflare, add a request header transform rule (**Rules → Overview → Create rule → Request Header Transform Rule**) that sets the static header `X-Origin-Auth` to that secret ([request header modification](https://developers.cloudflare.com/rules/transform/request-header-modification/)), with the custom filter expression `(http.host eq "<domain>" and ssl)`. The hostname keeps the secret away from the origins of other hostnames in the zone. `ssl` keeps it off unencrypted connections: for a visitor on `http://`, Cloudflare reaches the origin over plain HTTP even in Full (strict) mode, so such a request arrives without the secret and gets 403, unless Always Use HTTPS redirected it first.
  3. Reload the Settings page. When it says 这次请求已带上密钥头 (this request carries the header), switch on 必须带密钥头 (header required). The switch stays disabled until the header arrives, so a broken rule cannot lock you out.
- **Bot Fight Mode**: off. It cannot be skipped for individual paths, and Cloudflare notes it may challenge mobile app traffic, which includes in-app browsers ([Bot Fight Mode](https://developers.cloudflare.com/bots/get-started/bot-fight-mode/)).
- **Caching**: no rule is needed; Cloudflare does not cache responses that carry `Cache-Control: no-store` or `Set-Cookie`, and every link response does. Never add a Cache Everything rule for this domain ([default cache behavior](https://developers.cloudflare.com/cache/concepts/default-cache-behavior/)).
- **Optional**: the Free plan allows one rate limiting rule, matched on path and counted per IP over 10 seconds ([rate limiting rules](https://developers.cloudflare.com/waf/rate-limiting-rules/)). Pointing it at the admin path blocks bursts of sign-in attempts at the edge; the program also locks an address after 5 failed sign-ins in 15 minutes.

## 6. Go-live checklist

- [ ] On a phone using mobile data, `https://<domain>/<slug>` opens WhatsApp with the right number and message.
- [ ] A second click from the same phone reaches the same number and shows as 回访 (Returning) in the latest clicks on the Statistics page.
- [ ] The link shared in a WhatsApp chat shows a preview, and the preview is not counted.
- [ ] The latest clicks show a country, which proves the Cloudflare header rule works.
- [ ] A request to the server's IP address without the secret header gets 403: `curl -sk -o /dev/null -w '%{http_code}\n' -H 'Host: <domain>' https://<server ip>/<slug>`.
- [ ] Port 8090 is unreachable from outside the server.
- [ ] On the server, `curl -s http://127.0.0.1:8090/healthz` prints `ok`.
- [ ] After `pkill -KILL -f /www/wwwroot/wa-router/wa-router`, the panel starts the program again within one minute. `-KILL` ends the program the way a crash does; a plain `pkill` asks it to stop cleanly, which a process supervisor may treat as a deliberate stop. If the panel does not restart it, run it under systemd as described below.
- [ ] The next day, `/www/wwwroot/wa-router/data/backups/` holds a backup.

Your own browser is marked when you sign in, and its clicks on the links are logged as 测试 (test) and not counted. Use a phone that has never signed in for the checks above.

## Running under systemd instead of the panel

Use this when the panel does not restart the program after a crash. Stop and remove the Go project in BaoTa first, so two copies never run; the second one would refuse to start anyway.

Create `/etc/systemd/system/wa-router.service`:

```ini
[Unit]
Description=WA Router
After=network-online.target
Wants=network-online.target

[Service]
User=www
Group=www
WorkingDirectory=/www/wwwroot/wa-router
ExecStart=/www/wwwroot/wa-router/wa-router -addr 127.0.0.1:8090 -data /www/wwwroot/wa-router/data
Restart=always
RestartSec=2
TimeoutStopSec=15
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
ReadWritePaths=/www/wwwroot/wa-router/data

[Install]
WantedBy=multi-user.target
```

Then create the data directory, which the program cannot create itself under `ProtectSystem=strict`, and start the service:

```sh
install -d -o www -g www -m 700 /www/wwwroot/wa-router/data
systemctl daemon-reload && systemctl enable --now wa-router
```

The log is `journalctl -u wa-router`. Keep a BaoTa site for the domain with its certificate and a reverse proxy to `http://127.0.0.1:8090`, so Nginx still forwards the domain to the program.

## Disk space

All data lives in `/www/wwwroot/wa-router/data`:

- `clicks.db`, the click log, holds 90 days of counted clicks at roughly 90 bytes each: about 0.8 GB at 100,000 clicks a day. The counting limits cap it at about 34 GB, reached only by sustained traffic at the system-wide limit of 30,000 clicks per 10 minutes.
- `main.db` holds the hourly statistics and is never trimmed. It grows with traffic and with how many different channel tags and referring sites the links see: from a few megabytes a year for a small site to about 1 GB a year for a site with 5 numbers, 26,000 clicks a day and many different tags.
- `backups/` holds seven full copies of `main.db`.

Keep free space for several times the size of `main.db`, and watch it in System status (剩余磁盘). On a completely full disk the program keeps serving links, but statistics are lost, and a restart can fail until space is freed.

## Upgrade

1. Upload the new binary as `/www/wwwroot/wa-router/wa-router.new`, then run `chmod 755` and `chown www:www` on it.
2. Run `mv /www/wwwroot/wa-router/wa-router.new /www/wwwroot/wa-router/wa-router`.
3. Restart the project. Links are down for about a second; schema changes apply automatically at start, and clicks queued at shutdown are written before the program exits.

## Backup and restore

- Every day at 04:00 (in the configured timezone) the program copies `main.db`, which holds the settings, sites, numbers and all statistics, to `data/backups/main-YYYY-MM-DD.db` and keeps the newest seven. Copy them off the server regularly.
- `main.db` and its backups hold the admin password hash, the keys that sign cookies and the origin secret, so keep every copy as private as the server itself. Changing the password, or running `reset-admin`, replaces the key that signs admin sessions, which makes a leaked copy useless for signing in. If a copy leaks, also replace the origin secret: in Settings, switch protection off, generate a new secret (重新生成), put the new value in the Cloudflare transform rule, reload Settings until it shows the header arrives, and switch protection on again.
- `clicks.db` is not backed up. Losing it loses the 90-day click log only, never the statistics; delete the file and restart to start a new one.
- To restore: stop the project, replace `data/main.db` with a backup, delete `data/main.db-wal` and `data/main.db-shm`, then start the project.

## Lost password or admin path

1. Stop the project.
2. Run `sudo -u www /www/wwwroot/wa-router/wa-router reset-admin -data /www/wwwroot/wa-router/data`. It clears the password, signs every session out and prints the admin path with a new setup token.
3. Start the project, open the admin path and finish setup with the new token.

## Locked out by origin protection

When protection is on and the Cloudflare rule is missing or changed, every request gets 403, including the admin panel. Add `-allow-unprotected` to the execution command and restart: protection is ignored until the program runs without the flag. Fix the rule, or switch protection off in Settings, then remove the flag and restart.

## Troubleshooting

| Symptom | Likely cause | Fix |
| --- | --- | --- |
| 502 Bad Gateway | The program is not running, or the project port differs from `-addr` | Start the project, make the two match, read the project log |
| 403 on every link | Protection is on but the header is missing or wrong | Check the transform rule's value; see "Locked out by origin protection" |
| 403 on `http://` addresses only | Always Use HTTPS is off, and the header rule adds the secret to HTTPS requests only | Turn on Always Use HTTPS, or publish `https://` links |
| Country column empty | Requests do not carry the secret header, so Cloudflare's headers are not trusted | Check that the transform rule exists and its value matches the secret in Settings |
| Every visitor gets the same number | A cache rule is caching the redirects | Remove that rule for this domain |
| 400 Bad Request on one link | The link contains a `%` that is not followed by two hexadecimal digits | Write `%` as `%25`, or make the link with the generator |
| Startup error about the data directory owner | The command ran as a different user | Run it as the user the error names |
| Startup error: already using this data directory | A second copy, or `reset-admin`, while the project runs | Stop the duplicate |
| Startup error: `main.db: disk I/O error` or `database or disk is full` | The disk is full | Free disk space (see "Disk space"), then start the project |
| Clicks not counted while links work | A counting limit was reached, or writes are failing | Check System status in Settings |
