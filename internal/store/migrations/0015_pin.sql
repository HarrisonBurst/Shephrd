ALTER TABLE main_coordinator ADD COLUMN pi_model TEXT NOT NULL DEFAULT '';
ALTER TABLE main_coordinator ADD COLUMN snapshot TEXT NOT NULL DEFAULT '';

CREATE TABLE pin_reviews (
    event INTEGER PRIMARY KEY REFERENCES events(seq),
    task INTEGER NOT NULL UNIQUE REFERENCES tasks(id),
    binding TEXT NOT NULL,
    claimed INTEGER NOT NULL DEFAULT 0,
    choice TEXT NOT NULL DEFAULT '' CHECK(choice IN ('','pin','pause')),
    reason TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL DEFAULT '',
    recorded TEXT NOT NULL DEFAULT ''
);
