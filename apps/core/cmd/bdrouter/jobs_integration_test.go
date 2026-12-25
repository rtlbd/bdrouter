//go:build integration

package main

import (
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rtlbd/bdrouter/apps/core/internal/devseed"
	"github.com/rtlbd/bdrouter/apps/core/internal/platform/config"
	"github.com/rtlbd/bdrouter/apps/core/migrations/migrationstest"
)

// Every step of the clean-up finds the one row that is ripe for it, and the head of the audit
// chain, with the row that a clean-up step wrote, reaches the file. A step that is not wired or
// that the role of the application may not do leaves its counter at zero.
func TestTheWorkerCleansUpAndExportsTheAuditChain(t *testing.T) {
	roles := migrationstest.New(t)
	owner := migrationstest.Connect(t, roles.Owner)
	if _, err := devseed.Run(t.Context(), owner, config.NewSecret("dev-only-test-pepper")); err != nil {
		t.Fatal(err)
	}
	for step, sql := range map[string]string{
		"expire_api_keys": "UPDATE api_keys SET created_at = now() - interval '2 days', expires_at = now() - interval '1 second'",
		"expire_approval_requests": `INSERT INTO approval_requests (id, kind, subject_type, subject_id, payload, reason, status, requested_by, created_at)
			SELECT gen_random_uuid(), 'org_limit_change', 'organization', o.id, '{}', 'old', 'pending', s.id, now() - interval '169 hours'
			  FROM organizations o, staff_users s`,
		"delete_customer_sessions_and_tokens": `INSERT INTO sessions (id, user_id, token_hash, expires_at)
			SELECT gen_random_uuid(), id, sha256('1'), now() - interval '31 days' FROM users`,
		"delete_staff_sessions": `INSERT INTO staff_sessions (id, staff_user_id, token_hash, expires_at)
			SELECT gen_random_uuid(), id, sha256('1'), now() - interval '31 days' FROM staff_users`,
		"delete_idempotency_keys": `INSERT INTO idempotency_keys (scope, key, request_hash, state, locked_until, expires_at)
			VALUES ('test', 'old', '', 'in_progress', now(), now() - interval '1 second')`,
		"delete_security_events": `INSERT INTO security_events (id, kind, actor_type, created_at)
			VALUES (gen_random_uuid(), 'login_failed', 'user', now() - interval '91 days')`,
	} {
		if _, err := owner.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	env := workerEnv(serveEnv(t, "", roles.Worker.Reveal(), ""))
	env["AUDIT_EXPORT_INTERVAL"], env["AUDIT_VERIFY_INTERVAL"], env["CLEAN_UP_INTERVAL"] = "100ms", "100ms", "100ms"
	stop := start(t, env, "worker")

	missing := func(metrics string) (steps []string) {
		for _, step := range cleanUpSteps() {
			if !strings.Contains(metrics, `bdrouter_retention_rows_total{step="`+step.Name+`"} 1`+"\n") {
				steps = append(steps, step.Name)
			}
		}
		return steps
	}
	var heads, metrics string
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		data, err := os.ReadFile(env["AUDIT_HEAD_FILE"])
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		heads = string(data)
		if _, metrics = get(t, env["INTERNAL_LISTEN_ADDR"], "/metrics"); heads != "" && len(missing(metrics)) == 0 {
			break
		}
	}
	if steps := missing(metrics); len(steps) != 0 {
		t.Errorf("these steps did not do their one row: %q", steps)
	}
	var head []byte
	if err := owner.QueryRow(t.Context(), "SELECT row_hash FROM audit_logs ORDER BY seq DESC LIMIT 1").Scan(&head); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(heads, hex.EncodeToString(head)) {
		t.Errorf("the head is not in the file: %q", heads)
	}
	for line := range strings.Lines(metrics) {
		if strings.HasPrefix(line, "bdrouter_retention_alerts_total{") || strings.HasPrefix(line, "bdrouter_audit_alerts_total{") {
			t.Errorf("an alert: %s", line)
		}
	}

	// Exit criterion 5 of Phase 3: whoever owns the database rewrites the whole log, with correct
	// hashes. The head outside of the database gives it away.
	if _, err := owner.Exec(t.Context(), `
		ALTER TABLE audit_logs DISABLE TRIGGER USER;
		DO $$ DECLARE r audit_logs; prev bytea; BEGIN
			FOR r IN SELECT * FROM audit_logs ORDER BY seq LOOP
				r.action := 'user.viewed';
				IF prev IS NOT NULL THEN r.prev_hash := prev; END IF;
				prev := audit_row_hash(r);
				UPDATE audit_logs SET action = r.action, prev_hash = r.prev_hash, row_hash = prev WHERE seq = r.seq;
			END LOOP;
			UPDATE audit_chain SET row_hash = prev;
		END $$;
		ALTER TABLE audit_logs ENABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	alarm := regexp.MustCompile(`bdrouter_audit_alerts_total\{event="head_mismatch"\} [1-9]`)
	for deadline := time.Now().Add(15 * time.Second); !alarm.MatchString(metrics); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the rewritten log raised no alert")
		}
		_, metrics = get(t, env["INTERNAL_LISTEN_ADDR"], "/metrics")
	}
	if regexp.MustCompile(`event="chain_(broken|gap)"\} [1-9]`).MatchString(metrics) {
		t.Error("the rewritten chain is not consistent, so the test shows less than it says")
	}
	if code, text := stop(); code != exitOK || strings.Contains(text, secretMarker) {
		t.Errorf("exit code %d: %s", code, text)
	}
}
