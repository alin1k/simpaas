# simpaas

simpaas (simple PaaS) is a lightweight, self-hosted Coolify/Vercel alternative for one person and one server. Full control matters more than feature parity; overlap with Coolify is fine.

**Status:** phase 1. Step 1, the deploy engine used from the command line, is finished and runs locally. Next is step 2.

Steps of phase 1:

1. Deploy engine: container and static deploys, rollback, startup recovery, commands (done)
2. API for the dashboard with login, and encrypted env vars
3. Minimal dashboard
4. GitHub build workflow, GHCR and the deploy endpoint
5. GitHub App
6. Real VPS: install script, domain, HTTPS

## Commands

- Build: `go build -o bin/simpaas ./cmd/simpaas`
- Run: `./bin/simpaas serve` (state goes in `./data`, apps are at `127.0.0.1:8080`; change them with `-data` and `-listen`)
- Use: `./bin/simpaas help` lists the commands. They reach a running `serve` through a private socket in the data folder.
- Test: `go vet ./... && go test ./...` (needs Docker running; add `-short` to skip those tests)

## Hard constraints

- The platform must run on a **1 core / 2 GB VPS** alongside at least 2-3 small personal apps. Weigh every dependency and background process against that.
- **Go**, shipped as a single binary with the dashboard's static files embedded. No Node on the server.
- **Images are built in GitHub Actions**, never on the VPS, and stored on GHCR.
- Out of scope: multiple servers, teams and roles, Kubernetes, building images on the VPS.

## Proposed design

Discussed but open to change. If there is a good reason to deviate, raise it with the user first.

- **SQLite** for platform state.
- **Caddy** as reverse proxy. Its whole config is generated from SQLite on each change and loaded by running `caddy reload` inside its container, so the admin API is never reachable from the apps.
- **One shared Postgres**, with a database and user per app.
- **GitHub App** to link repos and commit the build workflow.
- Dashboard is private (Tailscale or Cloudflare Access). Only the deploy endpoint and the apps are public.
- In the design from day one:
  - a **job table** for deploys, backups and cron
  - an **event log**
  - an **API the dashboard itself uses**, so the MCP server can reuse it

### App types and routing

- Each app has a type:
  - **container**: APIs and server-rendered frontends (such as Next.js with SSR).
  - **static**: built frontend files that Caddy serves directly, with no container of their own.
- Routes have their own table (hostname, path, app), so several apps can share a domain. The default for an API plus a frontend is one domain: `/api/*` goes to the container with the path unchanged, everything else to the static app.
- Static apps fall back to `index.html` for unknown pages, so client-side routing works. Missing scripts and other files return 404.
- An API and its frontend are two apps that deploy independently, even from one repo. They don't switch at the same instant, so API changes must keep working with the previous frontend.
- Frontend env vars such as `VITE_API_URL` are fixed at build time, so they are set in GitHub Actions, not in the platform.

### Runtime and installation

- The platform binary runs directly on the VPS as a **systemd service**, not in Docker. Caddy, Postgres and the apps run as Docker containers, so they keep serving while the platform restarts.
- State lives in one data folder, such as `/var/lib/simpaas`: the SQLite database and settings.
- GitHub Actions builds the binary for x86 and ARM and publishes it to **GitHub Releases**.
- A new VPS is set up with a single **install script**, run once over SSH. It:
  1. installs Docker if missing
  2. detects the CPU type and downloads the matching binary
  3. creates the data folder and the env var encryption key
  4. sets up and starts the systemd service, which then starts Caddy
  5. prints the dashboard address and a one-time setup link
- Login, GitHub connection and the first app are then set up in the browser.
- Updating means replacing the binary and restarting the service. Moving servers means running the installer, then restoring from R2 (phase 3).
- The install script is written when the real VPS is connected; until then the binary runs locally.

## Deploy flow

### Container apps

1. Push to GitHub; Actions builds the image and pushes it to GHCR.
2. The workflow calls the platform's deploy endpoint.
3. The platform pulls the image while the old container is still running. If the pull fails, nothing changes.
4. The old container is stopped but kept. Until a version is running again, visitors get Caddy's plain 502 error; a custom "updating" page is left out for now to keep things simple.
5. The new container starts and is health checked (30 seconds by default, configurable per app).
6. If healthy: Caddy switches to it, SQLite marks it active, then the old container's logs are saved and it is removed.
7. If not: the new container's logs are saved and it is removed, the old one starts again and the deploy is marked failed. Caddy was never switched, so it still points to the old one.

If the platform dies mid-deploy, startup restores whichever version SQLite marks active, recreating its container from the exact image if it is missing. Containers the database doesn't know are left alone.

Two versions of a container app never run at once. This was chosen for simplicity and accepts brief downtime on each deploy. Zero-downtime deploys may come later as a per-app option.

### Static apps

Same pipeline, but the image holds only the built files, in `/site`, and is never run (`FROM scratch` plus `COPY dist /site`). Links inside it are refused.

1. Actions builds the frontend, pushes the image to GHCR and calls the deploy endpoint.
2. The platform pulls the image, copies its files into a new folder for that deploy and checks that `index.html` exists.
3. Caddy switches to the new folder, then SQLite marks it active. There is no downtime.
4. The previous folder is kept for rollback, and older ones are deleted.

If any step fails, the old folder keeps being served. Startup recovery works the same way: Caddy points to the folder SQLite marks active.

## Rules to respect in code

- Run one deploy at a time. For container apps, always stop the old container before starting the new one.
- Never remove the old container until the new one is healthy, receiving traffic and marked active.
- A failed deploy restores the container, not the database. Until snapshots exist, app migrations must still work with the old code.
- Docker socket access is effectively root on the server; treat code that touches it accordingly.
- Encrypt stored env vars, and keep a copy of the key off the server.
- Stream backups straight to R2, one at a time, without temporary files.
- Docker deletes logs with the container, so save logs from old deploys separately.
- Container app images must match the VPS CPU architecture (ARM or x86). Static images only hold files, so this doesn't apply to them.

## Phases

Each phase is finished only when its "done when" check passes.

1. **Deploy loop** (current): Go service, login, minimal dashboard, GitHub App, build workflow, basic env vars, health-checked deploys, static apps, shared-domain routing, HTTPS. The app type and routes table are in the schema from the start; static deploys are built right after the container flow works.
   - Done when a `git push` updates a live app with only brief downtime, a broken build leaves the old version running, a failed health check brings it back automatically, and a static frontend shares a domain with its API.
2. **Daily operations:** live container logs, deploy history, rollback, image cleanup, memory limits, CPU/RAM/disk history per app.
   - Done when a bad deploy can be diagnosed and fixed without SSH.
3. **Data:** shared Postgres, quick queries, database cloning, scheduled backups to Cloudflare R2, restore, R2 bucket browser, backup of the platform itself.
   - Done when an app database has been restored and the platform rebuilt from R2 on a clean server.
4. **Domains, sleeping apps, previews:** automatic Cloudflare DNS, uploaded custom certificates, idle apps that stop and wake on request, a temporary URL per pull request (wildcard DNS).
   - Done when opening a PR gives a working URL and closing it removes everything.
5. **MCP server:** logs, status and resources, read-only by default, with optional actions such as deploy and rollback.
   - Done when Claude can find out why an app crashed from its logs.

## Undecided

Ask the user before work that depends on one of these. Once decided, move it to the relevant section above.

- VPS provider and CPU architecture
- Domain
- Dashboard frontend
- Tailscale or Cloudflare Access
- Test repo with a Dockerfile
- Persistent app files (once the basic deploy flow works): anything an app writes inside its container, such as uploads or its own SQLite file, is lost on the next deploy, because each version gets a new container. The leading idea is an optional persistent folder per app, kept in the data folder, mounted into every version and included in backups. Until then, apps must keep their data in Postgres or outside the server.
- Migration rollback (phase 3, not needed before): the leading idea is a per-app option to snapshot the database after the old container stops and restore it if the deploy fails. Visitors never reach the failed version, so none of their data is lost. The cost is longer downtime for larger databases.

## Keeping this file current

Update the status, current phase and undecided list as things change. Add build, run and test commands once they exist.
