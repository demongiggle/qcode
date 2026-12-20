package agent

import (
	"context"
	"io"
	"sync/atomic"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

type closableStubProvider struct {
	name   string
	closed atomic.Int64
}

func (p *closableStubProvider) Name() string { return p.name }

func (p *closableStubProvider) Complete(_ context.Context, _ llm.Request, _ llm.StreamCallback) (llm.Response, error) {
	return llm.Response{Message: llm.Message{Role: "assistant", Content: "ok"}}, nil
}

func (p *closableStubProvider) Close() error {
	p.closed.Add(1)
	return nil
}

func TestManagerClosesClosableProvidersOnCloseSwitchAndShutdown(t *testing.T) {
	mainProv := &closableStubProvider{name: "chatgpt"}
	childProv := &closableStubProvider{name: "chatgpt"}
	replacementProv := &closableStubProvider{name: "chatgpt"}

	manager := NewAgentManager(context.Background(), 4)
	manager.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		prov := childProv
		if main {
			prov = mainProv
		}
		toolset := manager.WrapToolset(id, &managerToolset{}, main)
		return New(prov, model, toolset, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := manager.CreateMain("gpt-6.2-sol"); err != nil {
		t.Fatal(err)
	}

	child, err := manager.Create("gpt-6.2-sol")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Close(child.ID); err != nil {
		t.Fatal(err)
	}
	if childProv.closed.Load() != 1 {
		t.Fatalf("child provider closed = %d, want 1 after Close()", childProv.closed.Load())
	}

	// SwitchBackend with the same provider instance must not close it.
	rev, err := manager.ConfigurationRevision("main")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SwitchBackend("main", rev, BackendSwitch{Provider: mainProv, Model: "gpt-6.2-sol"}); err != nil {
		t.Fatal(err)
	}
	if mainProv.closed.Load() != 0 {
		t.Fatalf("same-provider switch closed mainProv %d times, want 0", mainProv.closed.Load())
	}

	// SwitchBackend with a new provider closes the replaced provider.
	rev, err = manager.ConfigurationRevision("main")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SwitchBackend("main", rev, BackendSwitch{Provider: replacementProv, Model: "gpt-6.2-sol"}); err != nil {
		t.Fatal(err)
	}
	if mainProv.closed.Load() != 1 {
		t.Fatalf("replaced provider closed = %d, want 1 after SwitchBackend()", mainProv.closed.Load())
	}
	if replacementProv.closed.Load() != 0 {
		t.Fatalf("active replacement provider closed early: %d", replacementProv.closed.Load())
	}

	// Shutdown closes all remaining active session providers.
	manager.Shutdown()
	if replacementProv.closed.Load() != 1 {
		t.Fatalf("replacement provider closed = %d, want 1 after Shutdown()", replacementProv.closed.Load())
	}
}
