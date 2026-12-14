CREATE TABLE manual_pi (
    id INTEGER PRIMARY KEY CHECK (id=1),
    session TEXT NOT NULL,
    turn INTEGER NOT NULL,
    pid INTEGER NOT NULL,
    started TEXT NOT NULL,
    pi_model TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'running',
    kind TEXT NOT NULL DEFAULT 'interactive',
    interactive_snapshot TEXT NOT NULL DEFAULT '',
    ready INTEGER NOT NULL DEFAULT 0,
    item INTEGER NOT NULL DEFAULT 0
);

CREATE TRIGGER invalidate_manual_pi AFTER INSERT ON main_coordinator
BEGIN
    UPDATE manual_pi SET state='invalid',ready=0;
END;
