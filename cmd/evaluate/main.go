// Command evaluate scores incident reports against the demo scenarios'
// known causes: the evidence-only report and any AI investigations already
// run. It only reads the database and never calls a model.
package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/MANASYUC/incidentlens/internal/incidents"
	"github.com/MANASYUC/incidentlens/internal/investigate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "evaluate:", err)
		os.Exit(1)
	}
}

func run() error {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		// The local Compose stack's development database.
		url = "postgres://incidentlens:incidentlens@localhost:5432/incidentlens?sslmode=disable" //nolint:gosec // no secret: compose.yaml says the same
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	scores, err := investigate.Evaluate(ctx, pool, investigate.NewCollector(pool, incidents.DefaultRules()), investigate.NewJobs(pool))
	if err != nil {
		return err
	}
	if len(scores) == 0 {
		fmt.Println("No incidents yet. Start a scenario from Demo controls first.")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "INCIDENT\tSCENARIO\tREPORT\tVERDICT\tTIME\tTOKENS\tWARNINGS\tDETAIL")
	type total struct{ graded, correct int }
	totals := map[string]*total{}
	for _, s := range scores {
		scenario := s.Scenario
		if scenario == "" {
			scenario = "-"
		}
		fmt.Fprintf(w, "#%d %s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\n", s.IncidentID, s.Service, scenario, s.Source,
			s.Verdict, s.Duration.Round(time.Millisecond), s.Tokens, s.Warnings, s.Detail)
		if s.Verdict == "ungraded" {
			continue
		}
		if totals[s.Source] == nil {
			totals[s.Source] = &total{}
		}
		totals[s.Source].graded++
		if s.Verdict == "correct" {
			totals[s.Source].correct++
		}
	}
	if err := w.Flush(); err != nil {
		return err
	}
	var names []string
	for n := range totals {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Println()
	for _, n := range names {
		fmt.Printf("%s: %d of %d correct\n", n, totals[n].correct, totals[n].graded)
	}
	return nil
}
