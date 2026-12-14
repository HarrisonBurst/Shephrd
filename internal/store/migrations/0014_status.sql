ALTER TABLE coordination_receipts RENAME TO previous_receipts;
DROP INDEX coordination_answer;
DROP INDEX coordination_pause;
CREATE TABLE coordination_receipts (
    id INTEGER PRIMARY KEY,
    task INTEGER NOT NULL,
    request INTEGER NOT NULL,
    question INTEGER NOT NULL,
    revision TEXT NOT NULL,
    intent TEXT NOT NULL,
    state TEXT NOT NULL,
    choice TEXT NOT NULL CHECK(choice IN ('continue','status','pause','answer')),
    situation TEXT NOT NULL,
    reason TEXT NOT NULL,
    action TEXT NOT NULL,
    recorded TEXT NOT NULL
);
CREATE UNIQUE INDEX coordination_answer ON coordination_receipts(task,request,question,revision) WHERE choice != 'pause';
CREATE UNIQUE INDEX coordination_pause ON coordination_receipts(task,request,question,revision,intent,state) WHERE choice = 'pause';

INSERT INTO coordination_receipts SELECT * FROM previous_receipts;
DROP TABLE previous_receipts;
CREATE UNIQUE INDEX one_status_check ON coordination_receipts(task,request) WHERE choice='status';
