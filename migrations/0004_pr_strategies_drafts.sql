-- PR merge strategies and draft pull requests.

ALTER TABLE pull_requests ADD COLUMN merge_method text NOT NULL DEFAULT 'merge';

ALTER TABLE pull_requests ADD COLUMN draft boolean NOT NULL DEFAULT false;
