ALTER TABLE inbox_items ADD COLUMN archive_key TEXT NOT NULL DEFAULT '';
ALTER TABLE inbox_items ADD COLUMN archive_generation INTEGER NOT NULL DEFAULT 0;

CREATE TRIGGER changed_decision AFTER INSERT ON events
WHEN NEW.name IN ('task.reply','task.escalated','task.withdrawn')
BEGIN
    UPDATE inbox_items SET archive_key = ''
    WHERE task = NEW.task AND archive_key != '' AND event = CASE NEW.name
        WHEN 'task.reply' THEN json_extract(NEW.data,'$.reply_to')
        ELSE json_extract(NEW.data,'$.question') END;
END;

CREATE TRIGGER changed_closure AFTER UPDATE OF state ON tasks
WHEN (OLD.state = 'closed') != (NEW.state = 'closed')
BEGIN
    UPDATE inbox_items SET archive_key = '' WHERE task = NEW.id AND archive_key != ''
    AND event IN (SELECT seq FROM events WHERE task = NEW.id AND name = 'task.question');
END;
