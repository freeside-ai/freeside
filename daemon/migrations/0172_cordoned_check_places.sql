ALTER TABLE cordoned_check_admissions
    ADD COLUMN places INTEGER NOT NULL DEFAULT 1 CHECK (places IN (1, 2));
