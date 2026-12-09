package subagent

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSpawnFromFactoryIsolatesAndReleases(t *testing.T) {
	m := NewManager(Config{MaxChildren: 3})
	m.SetDriverFactory(func(*Contract) (StepDriver, error) {
		return &fakeDriver{max: 100000, completeAt: 1, specs: []string{"a"}}, nil
	})
	var mu sync.Mutex
	var released *FinalReport
	releasedCh := make(chan struct{})
	m.SetWorkdirIsolator(func(c *Contract) (string, func(*FinalReport, error), error) {
		return t.TempDir(), func(r *FinalReport, err error) {
			mu.Lock()
			released = r
			mu.Unlock()
			close(releasedCh)
		}, nil
	})
	c := runnerContract([]string{"a"})
	c.Isolation = IsolationWorktree
	id, err := m.SpawnFromFactory(context.Background(), c, "")
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	if _, err := m.AutonomousWait(context.Background(), id); err != nil {
		t.Fatalf("wait: %v", err)
	}
	select {
	case <-releasedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("isolated workdir never released")
	}
	mu.Lock()
	defer mu.Unlock()
	if released == nil || released.Status != "completed" {
		t.Fatalf("release got report %+v", released)
	}
}

func TestSpawnFromFactoryIsolationUnavailable(t *testing.T) {
	m := NewManager(Config{MaxChildren: 3})
	m.SetDriverFactory(func(*Contract) (StepDriver, error) { return &fakeDriver{max: 100000}, nil })
	c := runnerContract([]string{"a"})
	c.Isolation = IsolationWorktree
	if _, err := m.SpawnFromFactory(context.Background(), c, ""); err == nil {
		t.Fatal("expected error when isolation requested without isolator")
	}
}

func TestSpawnFromFactoryReleasesOnDriverError(t *testing.T) {
	m := NewManager(Config{MaxChildren: 3})
	m.SetDriverFactory(func(*Contract) (StepDriver, error) { return nil, errors.New("boom") })
	var gotErr error
	m.SetWorkdirIsolator(func(c *Contract) (string, func(*FinalReport, error), error) {
		return t.TempDir(), func(_ *FinalReport, err error) { gotErr = err }, nil
	})
	c := runnerContract([]string{"a"})
	c.Isolation = IsolationWorktree
	if _, err := m.SpawnFromFactory(context.Background(), c, ""); err == nil {
		t.Fatal("expected driver error")
	}
	if gotErr == nil {
		t.Fatal("isolated workdir must be released when spawn fails")
	}
}

func TestContractValidateIsolation(t *testing.T) {
	c := runnerContract([]string{"a"})
	c.Isolation = "container"
	if err := c.Validate(); err == nil {
		t.Fatal("unknown isolation must be rejected")
	}
}
