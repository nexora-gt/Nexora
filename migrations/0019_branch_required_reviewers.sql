ALTER TABLE branch_protections ADD COLUMN required_reviewers text[] NOT NULL DEFAULT '{}';
