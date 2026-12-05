package config

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"

	"qcode/internal/filelock"
	"qcode/internal/mcpclient"
)

func TestRuntimePreferenceWriterWaitsForCrossProcessLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	initial := []byte("# keep this comment\n")
	if err := os.WriteFile(path, initial, 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := filelock.Lock(lock, time.Second, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	operations := []string{"root", "model", "connection", "skills", "allowed-models", "mcp"}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	var children sync.WaitGroup
	defer func() { cancel(); children.Wait() }()
	results := make(chan error, len(operations))
	for _, operation := range operations {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRuntimePreferenceWriterChild$")
		cmd.Env = append(os.Environ(), "QCODE_TEST_RUNTIME_CONFIG_PATH="+path, "QCODE_TEST_RUNTIME_CONFIG_OPERATION="+operation)
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children.Add(1)
		go func() {
			defer children.Done()
			err := cmd.Wait()
			if err != nil {
				err = fmt.Errorf("%s child failed: %w\n%s", operation, err, output.String())
			}
			results <- err
		}()
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, operation := range operations {
		for {
			_, err := os.Stat(path + ".ready-" + operation)
			if err == nil {
				break
			}
			if !os.IsNotExist(err) || time.Now().After(deadline) {
				t.Fatalf("waiting for %s child: %v", operation, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	// A writer that bypasses the lock can change this file before release.
	time.Sleep(100 * time.Millisecond)
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, initial) {
		t.Fatalf("config changed while locked: %q, %v", before, err)
	}
	// A writer that reads before acquiring the lock would lose this change.
	if err := os.WriteFile(path, append(initial, []byte("interactive = true\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	for range operations {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := toml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	model, base := cfg.Providers["ollama"].Model, cfg.Providers["ollama"].BaseURL
	if !strings.HasPrefix(string(data), string(initial)) || cfg.Interactive == nil || !*cfg.Interactive ||
		cfg.MaxSteps == nil || *cfg.MaxSteps != 42 || model == nil || *model != "new-model" ||
		base == nil || *base != "http://localhost:11434" ||
		len(cfg.Skills.SelectedAlways) != 1 || cfg.Skills.SelectedAlways[0] != "review" ||
		len(cfg.Agents.AllowModels) != 1 || cfg.Agents.AllowModels[0].Model != "worker-model" ||
		cfg.MCPServers["helper"].Command != "helper-command" {
		t.Fatalf("config lost a concurrent change:\n%s", data)
	}
}

func TestRuntimePreferenceWriterChild(t *testing.T) {
	path := os.Getenv("QCODE_TEST_RUNTIME_CONFIG_PATH")
	if path == "" {
		t.Skip("subprocess fixture")
	}
	operation := os.Getenv("QCODE_TEST_RUNTIME_CONFIG_OPERATION")
	if err := os.WriteFile(path+".ready-"+operation, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writer := newRuntimePreferenceWriter(path)
	var err error
	switch operation {
	case "root":
		err = writer.PersistMaxSteps(42)
	case "model":
		err = writer.PersistModel("ollama", "new-model", "")
	case "connection":
		url := "http://localhost:11434"
		err = writer.PersistProviderConnection("ollama", &url, nil)
	case "skills":
		err = writer.PersistSelectedSkills(nil, []string{"review"})
	case "allowed-models":
		err = writer.PersistAllowedAgentModels([]AllowedAgentModel{{Provider: "ollama", Model: "worker-model", Role: "balanced"}})
	case "mcp":
		_, err = writer.AddMCPServer("helper", mcpclient.ServerConfig{Command: "helper-command"})
	default:
		t.Fatalf("unknown test operation %q", operation)
	}
	if err != nil {
		t.Fatal(err)
	}
}
