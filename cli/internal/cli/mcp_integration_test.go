package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestIntegrationMCPCommand runs the mcp command with a profile over an
// in-memory transport and calls its tools like a client would.
func TestIntegrationMCPCommand(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	ctx := context.Background()
	schema := fmt.Sprintf("pgics_mcpcmd_%d", time.Now().UnixNano())
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".orders (id int PRIMARY KEY, note text)",
		"INSERT INTO " + schema + ".orders SELECT g, 'n' || g FROM generate_series(1, 500) g",
	} {
		if _, err := src.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
		if _, err := tgt.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer src.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
	if _, err := tgt.ExecContext(ctx, "UPDATE "+schema+".orders SET note = 'x' WHERE id = 42"); err != nil {
		t.Fatal(err)
	}

	cfg := filepath.Join(t.TempDir(), "pgics.yaml")
	if err := os.WriteFile(cfg, []byte("profiles:\n  replica:\n"+
		"    source: env:PGICS_TEST_MCP_SOURCE\n"+
		"    target: env:PGICS_TEST_MCP_TARGET\n"+
		"    schema: ["+schema+"]\n"+
		"    show_keys: ["+schema+".orders]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_TEST_MCP_SOURCE", srcDSN)
	t.Setenv("PGICS_TEST_MCP_TARGET", tgtDSN)

	serverT, clientT := mcp.NewInMemoryTransports()
	old := mcpTransport
	mcpTransport = func() mcp.Transport { return serverT }
	defer func() { mcpTransport = old }()

	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(ctx, []string{"mcp", "--config", cfg, "--profile", "replica"}, &bytes.Buffer{}, &stderr)
	}()

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := cs.InitializeResult().ServerInfo.Version; v != Version {
		t.Errorf("server version %q, want %q", v, Version)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "diff_table",
		Arguments: map[string]any{"schema": schema, "name": "orders"}})
	if err != nil || res.IsError {
		t.Fatalf("diff_table: %v %+v", err, res)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Status    string `json:"status"`
		KeysShown bool   `json:"keys_shown"`
		Rows      []struct {
			Kind string `json:"kind"`
			Key  string `json:"key"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Status != "different" || !out.KeysShown || len(out.Rows) != 1 || out.Rows[0].Key != "(42)" || out.Rows[0].Kind != "changed" {
		t.Fatalf("diff_table: %s", raw)
	}
	// The DSNs must not leak into what the client sees.
	if strings.Contains(string(raw), srcDSN) || strings.Contains(cs.InitializeResult().Instructions, srcDSN) {
		t.Fatal("connection string in tool output")
	}

	cs.Close()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("mcp exited %d: %s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("mcp did not exit after the client closed the connection")
	}
	if !strings.Contains(stderr.String(), "serving MCP on stdin/stdout") {
		t.Errorf("stderr: %q", stderr.String())
	}
}
