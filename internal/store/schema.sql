-- Version 1 of the simpaas database. Times are Unix seconds.

CREATE TABLE apps (
    id                     INTEGER PRIMARY KEY,
    name                   TEXT NOT NULL UNIQUE,
    type                   TEXT NOT NULL CHECK (type IN ('container', 'static')),
    -- Container apps only; NULL for static apps.
    port                   INTEGER CHECK (port BETWEEN 1 AND 65535),
    health_path            TEXT CHECK (health_path LIKE '/%'),
    health_timeout_seconds INTEGER CHECK (health_timeout_seconds > 0),
    -- The version that should be serving. NULL until the first good deploy.
    -- Startup recovery trusts this column.
    active_deploy_id       INTEGER,
    created_at             INTEGER NOT NULL DEFAULT (unixepoch()),

    CHECK (
        (type = 'container' AND port IS NOT NULL AND health_path IS NOT NULL
            AND health_timeout_seconds IS NOT NULL)
        OR
        (type = 'static' AND port IS NULL AND health_path IS NULL
            AND health_timeout_seconds IS NULL)
    ),
    -- An app can only activate one of its own deploys.
    FOREIGN KEY (id, active_deploy_id) REFERENCES deploys (app_id, id)
) STRICT;

-- Separate from apps so several apps can share a hostname.
CREATE TABLE routes (
    id       INTEGER PRIMARY KEY,
    app_id   INTEGER NOT NULL REFERENCES apps (id),
    hostname TEXT NOT NULL,
    path     TEXT NOT NULL DEFAULT '/' CHECK (path LIKE '/%'),
    UNIQUE (hostname, path)
) STRICT;

CREATE INDEX routes_app ON routes (app_id);

-- One row per attempt to release a version of an app.
CREATE TABLE deploys (
    id          INTEGER PRIMARY KEY,
    app_id      INTEGER NOT NULL REFERENCES apps (id),
    image       TEXT NOT NULL, -- as requested, such as ghcr.io/me/app:main
    digest      TEXT,          -- the exact image, known after the pull
    status      TEXT NOT NULL DEFAULT 'queued'
                CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    error       TEXT,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    finished_at INTEGER,
    UNIQUE (app_id, id)
) STRICT;

-- The work queue. Backups and cron will add their own types later.
CREATE TABLE jobs (
    id          INTEGER PRIMARY KEY,
    type        TEXT NOT NULL CHECK (type IN ('deploy')),
    deploy_id   INTEGER NOT NULL UNIQUE REFERENCES deploys (id),
    status      TEXT NOT NULL DEFAULT 'queued'
                CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    error       TEXT,
    created_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    started_at  INTEGER,
    finished_at INTEGER
) STRICT;

-- The database itself refuses a second running job.
CREATE UNIQUE INDEX jobs_one_running ON jobs (status) WHERE status = 'running';

-- What happened, for people to read. Never used to make decisions.
CREATE TABLE events (
    id         INTEGER PRIMARY KEY,
    app_id     INTEGER REFERENCES apps (id),
    deploy_id  INTEGER REFERENCES deploys (id),
    level      TEXT NOT NULL CHECK (level IN ('info', 'error')),
    message    TEXT NOT NULL,
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
) STRICT;
