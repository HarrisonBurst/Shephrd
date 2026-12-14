CREATE TABLE main_review (
    generation INTEGER PRIMARY KEY AUTOINCREMENT,
    binding TEXT NOT NULL,
    kind TEXT NOT NULL,
    within_objective INTEGER NOT NULL DEFAULT 0,
    no_approval_required INTEGER NOT NULL DEFAULT 0,
    effects_clear INTEGER NOT NULL DEFAULT 0,
    foreground_answer TEXT NOT NULL DEFAULT ''
);

CREATE TRIGGER replace_review BEFORE INSERT ON main_review
BEGIN
    DELETE FROM main_review;
END;

CREATE TRIGGER invalidate_review AFTER UPDATE ON main_coordinator
BEGIN
    DELETE FROM main_review;
END;

CREATE TRIGGER disconnect_review AFTER DELETE ON main_coordinator
BEGIN
    DELETE FROM main_review;
END;
