CREATE TABLE inbox_viewers (
    id TEXT PRIMARY KEY NOT NULL,
    transport TEXT NOT NULL CHECK (transport IN ('local', 'ssh')),
    owner TEXT NOT NULL CHECK (owner = 'driver:main')
);
