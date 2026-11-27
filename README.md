# LinkedIn bot

Posts to your personal LinkedIn on a schedule, through LinkedIn's official API:

| What | When (Asia/Colombo, configurable) | Content |
|---|---|---|
| Portfolio project | 08:40 and 18:10 daily | One of the 17 projects in `data/projects.json`, with its cover image and live link |
| Tech news | 12:35 daily | Best story from the RSS feeds, written up in your voice, with a link card |
| Poll | Tue and Fri, 15:20 | A developer/tech-career poll, 3 days long |

Gemini (free tier) writes each post a few hours before its slot; set `LLM_PROVIDER=anthropic` to use Claude instead. In `MODE=review` you get an email and approve it on the admin page; in `MODE=auto` it goes out by itself.

Stack: Go 1.25, PostgreSQL 17, one distroless container. Runs as a Portainer stack on the Oracle VPS, behind a CloudPanel reverse proxy.

## Limits worth knowing

- **Feed posts only.** LinkedIn's API does not let apps edit your profile's *Projects* section; add those by hand.
- **Gemini free tier limits.** If Google returns 429 (quota), the bot retries the draft every 10 minutes; if a model isn't available on your free tier, set `GEMINI_MODEL` to another current Flash or Flash-Lite model.
- **Reconnect every 60 days.** Personal ("self-serve") LinkedIn apps get 60-day tokens with no refresh token. The bot emails you a week before expiry; reconnecting is one click on the admin page.
- **17 projects at 2 a day lasts 9 days.** After that the project slots are skipped unless `REPEAT_PROJECTS=true`, or you add more projects.

## 0. Get a Gemini API key (free)

Open <https://aistudio.google.com/apikey>, sign in with your Google account, click **Create API key**, and put it in `GEMINI_API_KEY`. The bot makes about 5 calls a day, well inside the free tier. Note that Google may use free-tier prompts to improve its products; the bot only sends your project descriptions and public news headlines.

## 1. Create the LinkedIn app (once)

1. Go to <https://www.linkedin.com/developers/apps> → **Create app**. LinkedIn requires a Company Page to link it to; use the 3logiq page.
2. **Products** tab → request **Sign In with LinkedIn using OpenID Connect** and **Share on LinkedIn** (both are instant).
3. **Auth** tab → add the redirect URL `https://linkedin-bot.3logiq.com/oauth/callback` and copy the **Client ID** and **Client Secret**.

## 2. CloudPanel: domain and SSL

1. Point a DNS A record, e.g. `linkedin-bot.3logiq.com`, at the VPS (Cloudflare proxy on or off both work).
2. CloudPanel → **Add Site → Create a Reverse Proxy**. Domain `linkedin-bot.3logiq.com`, Reverse Proxy URL `http://127.0.0.1:8095`.
3. Site → **SSL/TLS → Actions → New Let's Encrypt Certificate**.

The container only listens on `127.0.0.1:8095`, so CloudPanel's Nginx is the only way in.

## 3. Deploy: GitHub Actions → GHCR → VPS (shows in Portainer)

Every push to `main` runs `.github/workflows/deploy.yml`:
**test** (vet + tests against a Postgres service) → **build** (`ghcr.io/malinanu/linkedin-bot:sha-xxxxxxx` + `:latest`, amd64 + arm64) → **deploy** (GitHub Environment `production`: SSH to the VPS, write `DEPLOY_PATH/.env` from the environment's secrets/variables, `docker compose pull && up -d`). Deploy is skipped until `VPS_HOST` and `VPS_USER` are set. The stack is named `linkedin-bot`, so Portainer lists it and you can view logs, restart and so on from there.

**Secrets and settings** live only in the `production` environment (repo → Settings → Environments). To (re)load them from a local `.env`, run `scripts/github-env-setup.sh` (Git Bash). It sends the values to `gh` on stdin and never echoes them.

**SSH keys** (on your PC, never committed):
- `~/.ssh/linkedin-bot-ci`: CI → VPS. The private key is the `VPS_SSH_KEY` secret. Add the `.pub` to `~/.ssh/authorized_keys` of `VPS_USER`. Set `VPS_KNOWN_HOSTS` to the output of `ssh-keyscan -t ed25519 <host>`.
- `~/.ssh/linkedin-bot-repo`: read-only repo deploy key, for cloning on the VPS or Portainer Git stacks.

**One-time VPS setup** (as a sudo user):
```bash
sudo install -d -o $VPS_USER -g $VPS_USER /opt/linkedin-bot
sudo usermod -aG docker $VPS_USER
echo '<contents of linkedin-bot-ci.pub>' >> /home/$VPS_USER/.ssh/authorized_keys
```

**Database: existing Postgres on the VPS host.** The container reaches it as `host.docker.internal` (`extra_hosts: host-gateway`):
```sql
CREATE ROLE linkedin_bot LOGIN PASSWORD '<DB_PASSWORD from .env>';
CREATE DATABASE linkedin_bot OWNER linkedin_bot;
```
- `postgresql.conf`: `listen_addresses = 'localhost,172.17.0.1'`
- `pg_hba.conf`: `host linkedin_bot linkedin_bot 172.16.0.0/12 scram-sha-256`
- Reload Postgres. Migrations run automatically on bot start.

If your Postgres runs in a container, set the `DATABASE_URL` host to that container's name and attach the bot to its network.

**Manual redeploy from Portainer:** add a registry (Registries → Add → Custom, `ghcr.io`, your GitHub user, a PAT with `read:packages`). Then use the stack's *Pull and redeploy*.

**Local full stack** (its own Postgres, local build):
`docker compose -f docker-compose.yml -f docker-compose.local.yml --env-file .env up --build`

## Test run (do this before going live)

**Step 1: preview on your PC (no LinkedIn, no database, 2 minutes).** Needs Go 1.25+ and only the Gemini key:

```powershell
# Windows PowerShell, inside the linkedin-bot folder
$env:GEMINI_API_KEY="your-key"
go run ./cmd/linkedin-bot preview all              # one project post, one news post, one poll
go run ./cmd/linkedin-bot preview project frostvale
go run ./cmd/linkedin-bot preview news
```
```bash
# Pop!_OS / bash
GEMINI_API_KEY=your-key go run ./cmd/linkedin-bot preview all
```
It prints each post as it would read on LinkedIn. Run it a few times; if the tone is off, the prompts are in `internal/content/writer.go`.

**Step 2: dry run on the VPS.** Deploy the stack with `DRY_RUN=true` and `MODE=review` (sections 2–4 below), then:
- **Test the writer** on the admin page previews any project, a news post or a poll, with the image, exactly as it will look.
- Set `DRAFT_LEAD=24h` temporarily and click **Check schedule now** to fill the queue for the next day, then approve and **Post now**. In dry-run mode it is only logged (`docker logs linkedin-bot-bot-1`), never sent.

**Step 3: one real post.** Set `DRY_RUN=false`, update the stack, open one draft and click **Post now**. Check it on your profile (you can delete it there if you want). Then set `DRAFT_LEAD` back to `3h` and let the schedule run.

## 4. First run

1. Open `https://linkedin-bot.3logiq.com`, sign in with `ADMIN_USER` / `ADMIN_PASSWORD`, click **Connect LinkedIn** and approve.
2. Follow **Test run** steps 2 and 3 above.
3. Keep `MODE=review` for the first week, then switch to `auto` if you're happy with the drafts.

## Daily use

- **Approve**: posts at its slot. **Post now**: posts immediately. **Rewrite**: the writer produces a fresh version. **Skip**: drops that slot. You can edit text, hashtags and poll options before approving.
- Drafts not approved within `REVIEW_GRACE` (2 h) after their slot expire, and the project goes back into rotation.
- Failed posts retry 3 times (5 minutes apart) on rate limits or LinkedIn outages, then email you.

## Editing projects

`data/projects.json` is baked into the image; posting order is the file order. Fill in any missing details (dates aren't needed for posts), add new projects with an image in `data/images/`, or set `"enabled": false` to hold one back. Then push to `main`; CI rebuilds and redeploys.

## Settings

All in `.env.example`. The main ones are `LLM_PROVIDER`, `GEMINI_MODEL`, `MODE`, `DRY_RUN`, `PROJECT_TIMES`, `NEWS_TIMES`, `POLL_DAYS`, `POLL_TIMES`, `NEWS_FEEDS`, `DEFAULT_HASHTAGS`, `REPEAT_PROJECTS` and the `SMTP_*` settings for Mailcow alerts. `LINKEDIN_API_VERSION` is LinkedIn's monthly API version (YYYYMM). Each version works for at least a year, so bump it about once a year.

## Development

```bash
go test ./...                                    # unit tests
TEST_DATABASE_URL=postgres://... go test ./...   # plus the scheduler/publisher tests against Postgres
```

Security notes: the LinkedIn token is AES-256-GCM encrypted in the database. The admin page uses Basic auth with CSRF-checked forms and strict CSP, and only works behind HTTPS. The container is read-only and runs as non-root. The bot only uses `openid profile w_member_social`, so it can post as you but cannot read your messages or network.
