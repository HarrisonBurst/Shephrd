ALTER TABLE runs ADD COLUMN launch_state TEXT CHECK (launch_state IN ('pending', 'admitted', 'ready', 'revoked'));
ALTER TABLE runs ADD COLUMN launch_state_at TEXT;
ALTER TABLE runs ADD COLUMN admit_by TEXT;
