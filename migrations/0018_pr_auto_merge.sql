ALTER TABLE pull_requests ADD COLUMN auto_merge boolean NOT NULL DEFAULT false;
ALTER TABLE pull_requests ADD COLUMN auto_merge_method text NOT NULL DEFAULT 'merge';
