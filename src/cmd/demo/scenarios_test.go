package main

import (
	"bytes"
	"context"
	"testing"
	"time"

	"draftea/wallet/internal/platform/pgtest"
)

// Every scenario checks its own claim and returns an error when it does not hold, so running them
// here keeps the demo from drifting away from the code it demonstrates.
func TestScenariosHoldTheirClaims(t *testing.T) {
	for name, sc := range scenarios {
		t.Run(name, func(t *testing.T) {
			db := pgtest.New(t, pgtest.DefaultPoolSize)
			db.EnsurePartitions(t, time.Now().UTC().Add(-partitionLookback), partitionDays)
			var out bytes.Buffer
			if err := sc.run(context.Background(), env{app: db.App, report: report{out: &out}}, nil); err != nil {
				t.Fatalf("%v\noutput:\n%s", err, out.String())
			}
			db.AssertInvariants(t)
		})
	}
}
