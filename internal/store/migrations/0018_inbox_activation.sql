CREATE TABLE inbox_activation (
    driver TEXT PRIMARY KEY NOT NULL,
    after_seq INTEGER NOT NULL
);

INSERT INTO inbox_activation(driver, after_seq)
SELECT driver, (SELECT COALESCE(MAX(seq), 0) FROM events)
FROM (
    SELECT owner AS driver FROM inbox_viewers
    UNION SELECT driver FROM inbox_items WHERE read_rev != ''
);

CREATE TRIGGER activate_inbox AFTER INSERT ON inbox_viewers
BEGIN
    INSERT INTO inbox_activation(driver, after_seq)
    VALUES (NEW.owner, (SELECT COALESCE(MAX(seq), 0) FROM events))
    ON CONFLICT(driver) DO NOTHING;
END;
