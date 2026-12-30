-- backfill-org.sql: give notifications created before migration V5 their real org.
--
-- V5 added notifications.organization_id NOT NULL with the default
-- 00000000-0000-0000-0000-000000000000, so every older row carries that value.
-- Inbox reads now filter by the caller's org, which would hide those rows.
-- Each IAM user belongs to exactly one org (iam.users.organization_id), so a
-- row's org follows from its user_id. Rows whose user IAM does not know are
-- reported and left alone.
--
-- Run once on the host, after a backup:
--   pg_dump -t notifications.notifications "$DB_URL" > notifications-before-backfill.sql
--
-- It needs a table user_org(user_id, organization_id) visible in the
-- notifications database:
--
--   * IAM in the same database (schema iam):
--       psql -v iam_same_db=1 "$DB_URL"        then at the prompt:  \i scripts/backfill-org.sql
--   * IAM in another database: export first, then load from the CSV:
--       psql -d "$IAM_DB_URL" -c "\copy (SELECT id, organization_id FROM iam.users) TO 'iam-user-org.csv' CSV"
--       psql -v iam_csv=iam-user-org.csv "$DB_URL"   then:  \i scripts/backfill-org.sql
--
-- The script stops with the transaction open. Check the counts it prints, then
-- type COMMIT; (or ROLLBACK;) at the same prompt. Do not run it with -f: psql
-- would exit and roll back. Running it again is harmless.

\set ON_ERROR_STOP on
\set zero '00000000-0000-0000-0000-000000000000'

BEGIN;

CREATE TEMP TABLE user_org (user_id uuid PRIMARY KEY, organization_id uuid NOT NULL) ON COMMIT DROP;

\if :{?iam_same_db}
INSERT INTO user_org SELECT id, organization_id FROM iam.users;
\elif :{?iam_csv}
-- psql does not expand variables inside \copy, so build the command first.
\set load_csv '\\copy user_org FROM ' :'iam_csv' ' CSV'
:load_csv
\else
\echo 'Set -v iam_same_db=1 or -v iam_csv=<file>; see the header.'
ROLLBACK;
\quit
\endif

SELECT count(*) AS rows_without_org
FROM notifications.notifications
WHERE organization_id = :'zero';

UPDATE notifications.notifications n
SET organization_id = u.organization_id
FROM user_org u
WHERE n.organization_id = :'zero'
  AND n.user_id = u.user_id;

-- What is left: rows with no user (for example email rows sent to a bare
-- address) or a user IAM no longer has. These stay on the all-zeros org.
SELECT count(*) AS still_without_org,
       count(*) FILTER (WHERE user_id IS NULL) AS of_which_no_user
FROM notifications.notifications
WHERE organization_id = :'zero';

\echo 'Review the counts above, then type COMMIT; or ROLLBACK;'
