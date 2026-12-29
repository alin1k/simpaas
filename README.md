# simpaas

simpaas (simple PaaS) is a small, self-hosted alternative to Coolify and Vercel, for one person and one server. It's a single Go program that releases your apps as Docker containers or static sites, puts Caddy in front of them, and goes back to the previous version when a release doesn't work.

It's designed for a VPS with 1 CPU core and 2 GB of memory. Images are built elsewhere, never on the server.

> **Status:** early development. The deploy engine works from the command line on a local machine. There is no dashboard, login, HTTPS or GitHub integration yet, so don't put it on a public server.

## What works today

- **Container apps**, with health checks and automatic rollback
- **Static sites**, served directly by Caddy with no downtime during a deploy
- **Shared domains**, such as an API at `/api/*` and a frontend on the rest
- **Recovery** after a crash or restart, even in the middle of a deploy
- **Saved logs** and an event history for every deploy

## Getting started

You need [Go](https://go.dev/dl/) 1.27.5 or newer and a running Docker. macOS with Docker Desktop is what it has been run on so far. It also builds for Linux on x86 and ARM.

Build it:

```bash
go build -o bin/simpaas ./cmd/simpaas
```

Start it, and leave it running:

```bash
./bin/simpaas serve
```

In another terminal, in the same folder, add an app and choose where it's reachable. This example uses Caddy's welcome page as the app:

```bash
./bin/simpaas app add hello -port 80
```

```bash
./bin/simpaas route add hello hello.localhost
```

```bash
./bin/simpaas deploy hello caddy:2.11.9-alpine
```

Then open <http://hello.localhost:8080>.

Stopping `serve` doesn't stop your apps. They and Caddy keep running in Docker.

## Commands

| Command | What it does |
|---|---|
| `simpaas serve` | Starts simpaas |
| `simpaas app add <name> -port <port>` | Adds a container app |
| `simpaas app add <name> -type static` | Adds a static site |
| `simpaas route add <app> <hostname> [path]` | Chooses where an app is reachable |
| `simpaas deploy <app> <image>` | Releases a new version and shows its progress |
| `simpaas status` | Shows apps and recent events |

Add `-h` to a command to see its options.

- **Data folder:** simpaas keeps its state in `./data`, relative to where you run it. To use another folder, pass `-data` to `serve` and to every other command.
- **Address:** apps are served at `127.0.0.1:8080`. Change it with `serve -listen`.
- **Paths:** a route covers the whole hostname by default. Quote a section, as in `'/api/*'`, so that your shell doesn't expand it.

## Preparing an image

simpaas always pulls images from a registry, so an image that only exists on your machine won't work. Private registries aren't supported yet.

**Container apps** need an image built for the server's CPU. The app must listen on the port you gave, and answer its health path with a success or a redirect. The health path is `/` and the time limit 30 seconds, unless you change them with `-health` and `-timeout`.

**Static sites** need an image with the built files in `/site`, including an `index.html`. The image is never run, so it can be built for any CPU:

```dockerfile
FROM scratch
COPY dist /site
```

Symbolic links in `/site` are refused. Unknown pages get `index.html`, so client-side routing works, and missing scripts and other files return 404.

## How a deploy works

Deploys run one at a time.

**Container apps** never have two versions running at once, so each deploy has a short gap in which visitors get a 502 error:

1. Pull the image while the old version keeps running.
2. Stop the old container, but keep it.
3. Start the new one and wait until it's healthy.
4. Send visitors to it, mark it active, save the old container's logs and remove it.

If the new version crashes or doesn't become healthy in time, its logs are saved, it's removed, and the old container starts again.

**Static sites** get a new folder for each version, and Caddy switches between them. If anything fails, the old version keeps being served.

If simpaas itself stops in the middle of a deploy, the next start restores the version marked active in its database.

## Current limits

- Env vars can't be set yet.
- Apps and routes can't be edited or removed yet.
- Files an app writes inside its container are lost on the next deploy.
- Old Docker images aren't cleaned up.

## Development

Run the checks and all tests. They need Docker, and use temporary containers that they remove afterwards:

```bash
go vet ./... && go test ./...
```

Skip the tests that need Docker:

```bash
go test -short ./...
```

| Folder | Contents |
|---|---|
| `cmd/simpaas` | The program and its commands |
| `internal/api` | The private API the commands use, over a socket in the data folder |
| `internal/deploy` | Deploys, health checks, rollback and startup recovery |
| `internal/docker` | Everything that talks to Docker |
| `internal/caddy` | Runs Caddy and generates its config |
| `internal/jobs` | Runs queued deploys one at a time |
| `internal/store` | The SQLite database |
| `internal/testdocker` | A temporary registry and test apps |

The design, rules and roadmap are in [CLAUDE.md](CLAUDE.md).
