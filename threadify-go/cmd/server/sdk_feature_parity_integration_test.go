package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exercise the same SDK actions against real Engine, NATS and PostgreSQL for
// each transport. Supply disposable services as for the standalone smoke test.
func TestStandaloneSDKFeatureParity(t *testing.T) {
	runStandaloneWorkload(t, false, func(t *testing.T, base, key string, pool *pgxpool.Pool) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var company, team string
		hash := sha256.Sum256([]byte(key))
		if err := pool.QueryRow(ctx, `SELECT a.company_id,s.team_id FROM api_keys a JOIN service_accounts s ON s.id=a.service_account_id WHERE a.key_hash=$1`, hex.EncodeToString(hash[:])).Scan(&company, &team); err != nil {
			t.Fatal(err)
		}
		otherTeam := uuid.NewString()
		if _, err := pool.Exec(ctx, `INSERT INTO teams(id,company_id,name,slug,is_default) VALUES($1,$2,'Parity peer',$3,false)`, otherTeam, company, otherTeam); err != nil {
			t.Fatal(err)
		}
		mint := func(team string) string {
			account, token := uuid.NewString(), "tf_"+uuid.NewString()
			hash := sha256.Sum256([]byte(token))
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`INSERT INTO service_accounts(id,company_id,team_id,name) VALUES($1,$2,$3,'Parity peer')`, []any{account, company, team}},
				{`INSERT INTO api_keys(id,service_account_id,company_id,key_hash,key_prefix,name) VALUES($1,$2,$3,$4,'tf_','Parity key')`, []any{uuid.NewString(), account, company, hex.EncodeToString(hash[:])}},
				{`INSERT INTO user_roles(principal_id,principal_type,role_name,assigned_by) VALUES($1,'service_account','admin',$1)`, []any{account}},
			} {
				if _, err := pool.Exec(ctx, q.sql, q.args...); err != nil {
					t.Fatal(err)
				}
			}
			return token
		}
		peerKey, crossKey := mint(team), mint(otherTeam)
		root, err := filepath.Abs("../../..")
		if err != nil {
			t.Fatal(err)
		}
		python := os.Getenv("THREADIFY_E2E_PYTHON")
		if python == "" {
			python = filepath.Join(root, "threadify-sdk-python", ".venv", "bin", "python")
		}
		clients := []struct {
			name, program, dir string
			args               []string
		}{
			{"javascript", "node", root, []string{filepath.Join(root, "threadify-go/scripts/sdk-feature-parity.mjs")}},
			{"go", "go", filepath.Join(root, "threadify-sdk-go"), []string{"test", "-race", ".", "-run", "^TestLiveFeatureParity$", "-count=1", "-timeout=110s", "-v"}},
			{"python", python, filepath.Join(root, "threadify-sdk-python"), []string{filepath.Join(root, "threadify-sdk-python/tests/live/feature_parity.py")}},
		}
		for _, client := range clients {
			for _, transport := range []string{"websocket", "grpc"} {
				t.Run(client.name+"/"+transport, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 110*time.Second)
					defer cancel()
					cmd := exec.CommandContext(ctx, client.program, client.args...)
					cmd.Dir = client.dir
					cmd.Env = append(os.Environ(), "THREADIFY_ENGINE_URL="+base, "THREADIFY_TEST_ROOT="+root,
						"THREADIFY_TEST_TRANSPORT="+transport, "THREADIFY_TEST_API_KEY="+key,
						"PYTHONPATH="+filepath.Join(root, "threadify-sdk-python"),
						"THREADIFY_TEST_PEER_KEY="+peerKey, "THREADIFY_TEST_CROSS_KEY="+crossKey)
					output, err := cmd.CombinedOutput()
					clean := string(output)
					for _, secret := range []string{key, peerKey, crossKey} {
						clean = strings.ReplaceAll(clean, secret, "[redacted]")
					}
					if err != nil {
						t.Fatalf("feature parity: %v\n%s", err, clean)
					}
					t.Log(clean)
				})
			}
		}
	})
}
