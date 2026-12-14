CREATE TABLE original_delegations (
    task INTEGER PRIMARY KEY REFERENCES tasks(id),
    driver TEXT NOT NULL,
    objective TEXT NOT NULL
);

CREATE TRIGGER record_delegation AFTER INSERT ON tasks
WHEN NEW.parent IS NULL AND NEW.role='driver'
BEGIN
    INSERT INTO original_delegations(task, driver, objective) VALUES(NEW.id, NEW.driver, NEW.objective);
END;
