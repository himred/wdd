package store

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
)

// The extraction a client tells goes to the last job of each file, done or
// still finishing, of that destination only.
func TestSetUnpack(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	d := &Destination{UserID: u.ID, Name: "home", Kind: "agent", Config: json.RawMessage(`{}`)}
	other := &Destination{UserID: u.ID, Name: "other", Kind: "agent", Config: json.RawMessage(`{}`)}
	s.AddDestination(ctx, d)
	s.AddDestination(ctx, other)

	job := func(dest int64, name string, done bool) int64 {
		t.Helper()
		j, err := s.CreateJob(ctx, u.ID, "https://h/"+name, dest)
		if err != nil {
			t.Fatal(err)
		}
		c, err := s.ClaimNext(ctx)
		if err != nil || c.ID != j.ID {
			t.Fatalf("claim %v %v", c, err)
		}
		c.DestinationID, c.Name, c.DestPath = dest, name, name
		if err := s.SetTransferring(ctx, c); err != nil {
			t.Fatal(err)
		}
		if done {
			s.Done(ctx, c.ID, 1, "/"+name, 0)
		}
		return c.ID
	}
	job(d.ID, "a.part1.rar", true)
	a2 := job(d.ID, "a.part1.rar", true) // downloaded again: this one
	job(other.ID, "a.part1.rar", true)
	b := job(d.ID, "a.part2.rar", false) // renamed, not yet marked done

	ids, err := s.SetUnpack(ctx, d.ID, []string{"a.part1.rar", "a.part2.rar"}, "failed", "password protected")
	slices.Sort(ids)
	if err != nil || !slices.Equal(ids, []int64{a2, b}) {
		t.Fatalf("ids %v %v, want %v", ids, err, []int64{a2, b})
	}
	j, _ := s.Job(ctx, a2)
	if j.Unpack != "failed" || j.UnpackError != "password protected" {
		t.Errorf("job %+v", j)
	}
}

// A destination is added with its extraction setting.
func TestAddDestinationUnpack(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	u, _ := s.EnsureAdmin(ctx, "admin")
	for _, on := range []bool{true, false} {
		d := &Destination{UserID: u.ID, Name: "d" + strconv.FormatBool(on), Kind: "local", Config: json.RawMessage(`{}`), Unpack: on}
		if err := s.AddDestination(ctx, d); err != nil {
			t.Fatal(err)
		}
		got, err := s.Destination(ctx, d.ID)
		if err != nil || got.Unpack != on {
			t.Errorf("unpack %v: got %+v %v", on, got, err)
		}
	}
}
