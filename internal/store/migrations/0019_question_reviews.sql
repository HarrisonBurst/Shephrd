CREATE TABLE question_reviews (
    event INTEGER PRIMARY KEY REFERENCES events(seq),
    session TEXT NOT NULL,
    attempted INTEGER NOT NULL DEFAULT 0,
    choice TEXT NOT NULL DEFAULT '',
    reason TEXT NOT NULL DEFAULT '',
    action TEXT NOT NULL DEFAULT '',
    recorded TEXT NOT NULL DEFAULT ''
);
CREATE INDEX pending_questions ON question_reviews(event) WHERE choice='';
