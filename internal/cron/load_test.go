package cron

import (
	"context"
	"testing"
	"time"
)

// memStore is an in-memory JobStore used to exercise scheduler load
// semantics without Postgres.
type memStore struct {
	jobs []Job
}

func (m *memStore) SaveJob(_ context.Context, job *Job) error {
	for i := range m.jobs {
		if m.jobs[i].ID == job.ID {
			m.jobs[i] = *job
			return nil
		}
	}
	m.jobs = append(m.jobs, *job)
	return nil
}

func (m *memStore) LoadJobs(_ context.Context) ([]Job, error) {
	out := make([]Job, len(m.jobs))
	copy(out, m.jobs)
	return out, nil
}

func (m *memStore) DeleteJob(_ context.Context, id string) error {
	for i := range m.jobs {
		if m.jobs[i].ID == id {
			m.jobs = append(m.jobs[:i], m.jobs[i+1:]...)
			return nil
		}
	}
	return ErrJobNotFound
}

func TestNewScheduler_LoadsJobsFromStore(t *testing.T) {
	persisted := time.Now().Add(time.Hour).UTC().Truncate(time.Minute)
	store := &memStore{jobs: []Job{
		{ID: "a", Schedule: "*/5 * * * *", Command: "echo a", Status: StatusActive, NextRun: persisted},
		{ID: "b", Schedule: "0 9 * * *", Command: "echo b", Status: StatusPaused},
		{ID: "c", Schedule: "* * * * *", Command: "echo c", Status: StatusActive}, // no next_run
	}}
	s, err := NewScheduler(Config{Store: store})
	if err != nil {
		t.Fatalf("NewScheduler: %v", err)
	}
	if got := len(s.ListJobs()); got != 3 {
		t.Fatalf("loaded %d jobs, want 3", got)
	}
	a, _ := s.GetJob("a")
	if !a.NextRun.Equal(persisted) {
		t.Errorf("job a NextRun = %v, want persisted %v", a.NextRun, persisted)
	}
	b, _ := s.GetJob("b")
	if !b.NextRun.IsZero() {
		t.Errorf("paused job b should keep zero NextRun, got %v", b.NextRun)
	}
	c, _ := s.GetJob("c")
	if c.NextRun.IsZero() || !c.NextRun.After(time.Now()) {
		t.Errorf("active job c without next_run should get a future NextRun, got %v", c.NextRun)
	}
}
