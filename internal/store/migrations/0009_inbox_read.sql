ALTER TABLE inbox_items ADD COLUMN read_rev TEXT NOT NULL DEFAULT '';

CREATE INDEX events_reply ON events(task, json_extract(data, '$.reply_to')) WHERE name = 'task.reply';
