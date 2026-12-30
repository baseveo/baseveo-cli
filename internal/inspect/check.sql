-- $1 is the exposed schema. Objects of extensions are not the project's.
WITH callers AS (
    SELECT oid, rolname FROM pg_catalog.pg_roles WHERE rolname IN ('anon', 'authenticated')
), relations AS (
    SELECT class.oid, class.relkind, class.relrowsecurity, class.reloptions,
           format('%I.%I', namespace.nspname, class.relname) AS name
    FROM pg_catalog.pg_class AS class
    JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = class.relnamespace
    WHERE namespace.nspname = $1 AND class.relkind IN ('r', 'p', 'v', 'm', 'f')
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend
                      WHERE classid = 'pg_catalog.pg_class'::regclass AND objid = class.oid AND deptype = 'e')
), privileges AS (
    SELECT relations.oid, callers.oid AS caller, callers.rolname, command
    FROM relations CROSS JOIN callers CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE', 'DELETE']) AS command
    WHERE has_table_privilege(callers.oid, relations.oid, command)
       OR (command <> 'DELETE' AND has_any_column_privilege(callers.oid, relations.oid, command))
), granted AS (
    SELECT oid, string_agg(DISTINCT rolname, ', ' ORDER BY rolname) AS roles FROM privileges GROUP BY oid
), policies AS (
    SELECT policy.*, format('%s on %s', quote_ident(policy.polname), policy.polrelid::regclass) AS name,
           concat_ws(' ', pg_get_expr(policy.polqual, policy.polrelid), pg_get_expr(policy.polwithcheck, policy.polrelid)) AS expression,
           coalesce(pg_get_expr(policy.polwithcheck, policy.polrelid), pg_get_expr(policy.polqual, policy.polrelid)) AS written
    FROM pg_catalog.pg_policy AS policy
), findings AS (
    SELECT 1 AS rank, 'error' AS level, 'rls_disabled' AS rule, name AS object,
           format('Row level security is off: %s can reach every row.', roles) AS problem,
           format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY; then write its policies.', name) AS fix
    FROM relations JOIN granted USING (oid) WHERE relkind IN ('r', 'p') AND NOT relrowsecurity
    UNION ALL
    SELECT 1, 'error', 'view_bypasses_rls', name,
           format('%s can read this view, which reads its tables as its owner and skips their policies.', roles),
           format('ALTER VIEW %s SET (security_invoker = true);', name)
    FROM relations JOIN granted USING (oid)
    WHERE relkind = 'v' AND NOT EXISTS (
        SELECT FROM pg_options_to_table(reloptions)
        WHERE option_name = 'security_invoker' AND option_value IN ('true', 'on', '1', 'yes'))
    UNION ALL
    SELECT 1, 'error', 'no_rls_possible', name,
           format('%s can reach it, and policies do not exist on a materialized view or a foreign table.', roles),
           format('REVOKE ALL ON %s FROM anon, authenticated; and read it through a function that checks the caller.', name)
    FROM relations JOIN granted USING (oid) WHERE relkind IN ('m', 'f')
    UNION ALL
    SELECT 1, 'error', 'policy_trusts_user_metadata', name,
           'The policy reads user_metadata, which users write themselves.',
           'Decide on baseveo.app_metadata(), which only your servers write.'
    FROM policies WHERE expression ~ 'user_metadata'
    UNION ALL
    SELECT 2, 'warning', 'policy_allows_every_write', policies.name,
           'The policy lets its roles write any row: its condition is true.',
           'Compare the row with the caller, such as owner = baseveo.user_id().'
    FROM policies JOIN relations ON relations.oid = polrelid
    WHERE polpermissive AND polcmd <> 'r' AND written = 'true'
      AND EXISTS (SELECT FROM callers WHERE callers.oid = ANY (polroles) OR 0 = ANY (polroles))
    UNION ALL
    SELECT 2, 'warning', 'policy_without_grant', policies.name,
           format('The policy is for %s, which has no such privilege on the table: requests get permission denied.', callers.rolname),
           format('GRANT %s ON %s TO %I;', needed.command, relations.name, callers.rolname)
    FROM policies JOIN relations ON relations.oid = polrelid
    JOIN callers ON callers.oid = ANY (polroles)
    CROSS JOIN LATERAL (SELECT CASE polcmd WHEN 'r' THEN 'SELECT' WHEN 'a' THEN 'INSERT' WHEN 'w' THEN 'UPDATE'
                                           WHEN 'd' THEN 'DELETE' ELSE 'SELECT, INSERT, UPDATE, DELETE' END AS command) AS needed
    WHERE NOT EXISTS (SELECT FROM privileges WHERE privileges.oid = relations.oid AND caller = callers.oid
                      AND (polcmd = '*' OR privileges.command = needed.command))
    UNION ALL
    SELECT 2, 'warning', 'grant_without_policy', name,
           format('Row level security is on without any policy: %s can use the table but see and write no row.', roles),
           'Write its policies, or revoke the grant if only your servers use it.'
    FROM relations JOIN granted USING (oid)
    WHERE relkind IN ('r', 'p') AND relrowsecurity AND NOT EXISTS (SELECT FROM policies WHERE polrelid = relations.oid)
    UNION ALL
    SELECT 2, 'warning', 'definer_function', procedure.oid::regprocedure::text,
           format('%s can call this SECURITY DEFINER function, which bypasses row level security%s.',
                  (SELECT string_agg(rolname, ', ' ORDER BY rolname) FROM callers WHERE has_function_privilege(callers.oid, procedure.oid, 'EXECUTE')),
                  CASE WHEN fixed THEN '' ELSE ', and its search_path is not set' END),
           CASE WHEN fixed THEN 'It never reads the caller: compare with baseveo.user_id() inside, or REVOKE EXECUTE ON it FROM PUBLIC, anon, authenticated.'
                ELSE 'Add SET search_path = '''' with qualified names, and check the caller inside with baseveo.user_id().' END
    FROM pg_catalog.pg_proc AS procedure
    JOIN pg_catalog.pg_namespace AS namespace ON namespace.oid = pronamespace
    CROSS JOIN LATERAL (SELECT EXISTS (SELECT FROM unnest(proconfig) AS setting WHERE setting LIKE 'search_path=%') AS fixed) AS path
    -- A function with a search_path that reads the caller is what the documentation asks for.
    WHERE nspname = $1 AND prosecdef AND prokind IN ('f', 'p')
      AND NOT (fixed AND pg_get_functiondef(procedure.oid) ~ 'baseveo\.(user_id|role|jwt|app_metadata|aal)\(')
      AND prorettype NOT IN ('trigger'::regtype, 'event_trigger'::regtype)
      AND EXISTS (SELECT FROM callers WHERE has_function_privilege(callers.oid, procedure.oid, 'EXECUTE'))
      AND NOT EXISTS (SELECT FROM pg_catalog.pg_depend
                      WHERE classid = 'pg_catalog.pg_proc'::regclass AND objid = procedure.oid AND deptype = 'e')
    UNION ALL
    SELECT 3, 'info', 'foreign_key_without_index', format('%I on %s', conname, relations.name),
           'No index starts with the columns of this foreign key: joins, and deletes in the referenced table, read the whole table.',
           format('CREATE INDEX ON %s (%s);', relations.name,
                  (SELECT string_agg(quote_ident(attname), ', ' ORDER BY position)
                   FROM unnest(conkey) WITH ORDINALITY AS key (number, position)
                   JOIN pg_catalog.pg_attribute ON attrelid = conrelid AND attnum = number))
    FROM pg_catalog.pg_constraint JOIN relations ON relations.oid = conrelid
    WHERE contype = 'f' AND conparentid = 0 AND NOT EXISTS (
        SELECT FROM pg_catalog.pg_index
        WHERE indrelid = conrelid AND indpred IS NULL
          AND (indkey::smallint[])[0:cardinality(conkey) - 1] @> conkey)
)
SELECT level, rule, object, problem, fix FROM findings ORDER BY rank, rule, object
