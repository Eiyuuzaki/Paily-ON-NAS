// Package pgtest provisions isolated, opt-in PostgreSQL test clusters.
package pgtest

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"github.com/Eiyuuzaki/paily-on-nas/internal/config"
	"github.com/Eiyuuzaki/paily-on-nas/internal/db"
	"gorm.io/gorm"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Never accept an external DSN. Even when explicitly enabled this only touches
// a new, password-protected disposable cluster bound to loopback.
func Open(t *testing.T) *gorm.DB {
	t.Helper()
	if os.Getenv("CHECKER_TEST_POSTGRES") != "1" {
		t.Skip("set CHECKER_TEST_POSTGRES=1 with initdb and pg_ctl on PATH")
	}
	tmp := t.TempDir()
	data, key := filepath.Join(tmp, "db"), filepath.Join(tmp, ".pgpass-init")
	var buf [24]byte
	rand.Read(buf[:])
	secret := hex.EncodeToString(buf[:])
	if err := os.WriteFile(key, []byte(secret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := func(name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = tmp
		for _, env := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(env), "PG") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		// A background postgres can inherit pg_ctl's stderr on Windows.
		// Run with a regular file, not a pipe whose EOF requires server exit.
		output := filepath.Join(tmp, name+"-"+args[len(args)-1]+".log")
		file, err := os.Create(output)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdout, cmd.Stderr = file, file
		err = cmd.Run()
		file.Close()
		if err != nil {
			out, _ := os.ReadFile(output)
			if name == "pg_ctl" {
				if log, readErr := os.ReadFile(filepath.Join(tmp, "postgres.log")); readErr == nil {
					t.Logf("temporary PostgreSQL: %s", log)
				}
			}
			t.Fatalf("%s: %v: %s", name, err, out)
		}
	}
	command("initdb", "-D", data, "-A", "scram-sha-256", "-U", "tester", "--pwfile", key, "--no-locale", "-E", "UTF8")
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	// pg_ctl passes single quotes literally on Windows. Set an empty value
	// without shell quoting so neither platform creates a shared socket.
	t.Cleanup(func() {
		if _, err := os.Stat(filepath.Join(data, "postmaster.pid")); err == nil {
			command("pg_ctl", "-D", data, "-m", "fast", "-w", "-t", "15", "stop")
		}
	})
	command("pg_ctl", "-D", data, "-l", filepath.Join(tmp, "postgres.log"), "-w", "-t", "15", "-o", fmt.Sprintf("-h 127.0.0.1 -p %d -c unix_socket_directories=", port), "start")
	dsn := fmt.Sprintf("host=127.0.0.1 port=%d user=tester password=%s dbname=postgres sslmode=disable connect_timeout=3", port, secret)

	cfg := &config.Config{}
	cfg.Database.Type = "postgres"
	cfg.Database.DSN = dsn
	database, err := db.Init(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	return database
}
