package prompt

import (
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/FlyTOmeLight/prompt-studio/internal/table"
	v1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

func testEvalLeases(
	t *testing.T,
	svc *Service,
	db *gorm.DB,
	w reqFn,
	golden string,
	started <-chan chan struct{},
	calls *atomic.Int32,
) {
	t.Helper()
	for _, mode := range []string{"replay", "reconciler", "late-finish"} {
		t.Run("expired-"+mode, func(t *testing.T) {
			before := calls.Load()
			req := data{"model": "lease", "cases": []data{{"id": "test", "grader": "non_empty"}}}
			post := func() *httptest.ResponseRecorder { return w("POST", golden, req, mode) }
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- post() }()
			var resume chan struct{}
			select {
			case resume = <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("no inference")
			}
			defer func() {
				if resume != nil {
					close(resume)
					<-done
				}
			}()
			pending := rd[v1.EvalRunResponse](t, post(), 200)
			if pending.Status != "running" || pending.FinishedAt != nil {
				t.Fatal(pending)
			}
			id := uuid.MustParse(pending.ID)
			if result := renewEval(db, id); result.Error != nil || result.RowsAffected != 1 {
				t.Fatal("live lease did not renew", result.Error)
			}
			res := db.Model(&table.PromptEvalRun{}).Where("id = ? AND lease_until > now()", pending.ID).
				Update("lease_until", gorm.Expr("clock_timestamp() - interval '1 second'"))
			if res.Error != nil || res.RowsAffected != 1 {
				t.Fatal("missing live lease", res.Error)
			}
			if result := renewEval(db, id); result.Error != nil || result.RowsAffected != 0 {
				t.Fatal("expired lease was revived", result.Error)
			}
			switch mode {
			case "reconciler":
				if err := svc.ReconcileExpired(t.Context()); err != nil {
					t.Fatal(err)
				}
			case "replay":
				if got := rd[v1.EvalRunResponse](
					t,
					post(),
					200,
				); got.Status != "error" ||
					got.ID != pending.ID {
					t.Fatal(got)
				}
			}
			if mode != "late-finish" {
				var row table.PromptEvalRun
				if err := db.Take(
					&row,
					"id = ?",
					pending.ID,
				).Error; err != nil || row.Status != "error" || row.LeaseUntil != nil ||
					row.FinishedAt == nil {
					t.Fatal("expired run was not finalized", row, err)
				}
			}
			close(resume)
			resume = nil
			for _, response := range []*httptest.ResponseRecorder{<-done, post()} {
				got := rd[v1.EvalRunResponse](t, response, 200)
				if got.ID != pending.ID || got.Status != "error" || got.FinishedAt == nil ||
					got.Summary.Error != evalLeaseExpired ||
					got.Summary.PassedCount != 0 {
					t.Fatal("late completion overwrote expired run", got)
				}
			}
			if calls.Load() != before+1 {
				t.Fatal("replayed a billed request")
			}
		})
	}
}

func testInferenceLimits(
	t *testing.T,
	w reqFn,
	gp, pg string,
	stored data,
	src func(string, string, ...string) data,
	pub func(reqFn, string, string, data) v1.ProjectVersion,
	calls *atomic.Int32,
) {
	t.Helper()
	before := calls.Load()
	source := src(strings.Repeat("{{x}}", 4096), "", "x")
	vars := data{"x": strings.Repeat("a", 64<<10)}
	inline := data{"promptType": "text", "promptSource": source}
	play := func(body data) []v1.PlaygroundCell {
		return rd[v1.PlaygroundRunResponse](t, w("POST", pg, body), 200).Cells
	}
	chat := data{"promptType": "chat", "promptSource": data{
		"body": data{
			"messages": []data{
				{"role": "user", "template": "Hello"},
				{"role": "placeholder", "name": "history", "required": true},
			},
		},
		"variablesSchema": data{"type": "object"},
	}}
	history := []data{{"role": "assistant", "content": strings.Repeat("a", maxRenderedPromptBytes)}}
	for _, body := range []data{
		{"targets": []data{chat}, "placeholders": data{"history": history}},
		{"targets": []data{inline}, "variables": vars},
		{"targets": []data{stored}, "userInput": strings.Repeat("a", maxRenderedPromptBytes+1)},
		{"targets": []data{stored}, "userInput": strings.Repeat("<", 50<<10)},
	} {
		cell := play(body)[0]
		if !strings.Contains(cell.Error, "byte limit") || cell.RenderedText != nil ||
			cell.RenderedMessages != nil {
			t.Fatal("oversized target", cell.Error)
		}
	}
	pub(w, gp, "repeat", data{"promptSource": source})
	body := data{"cases": []data{{"id": "repeat", "grader": "non_empty", "variables": vars}}}
	got := rd[v1.EvalRunResponse](t, w("POST", gp+"/versions/3/evals/golden", body, "repeat-eval"), 200)
	if got.Status != v1.EvalStatusInsufficientEvidence || got.Summary.LLMCalls != 0 ||
		!strings.Contains(got.Summary.Results[0].Error, "byte limit") ||
		calls.Load() != before {
		t.Fatal("oversized input caused inference", got)
	}
	model := data{"model": "good"}
	preview := play(
		data{
			"targets":   []data{inline},
			"models":    []data{model, model, model, model},
			"variables": data{"x": strings.Repeat("a", 38)},
		},
	)
	if !strings.Contains(preview[0].Error, "matrix exceeds byte limit") || calls.Load() != before {
		t.Fatal("matrix budget ignored duplicate rendered text", preview[0].Error)
	}
	matrix := play(
		data{
			"targets":   []data{stored, stored},
			"models":    []data{model, model, model, model},
			"userInput": strings.Repeat("b", 150<<10),
		},
	)
	if matrix[0].Output == "" || matrix[3].Output == "" || !strings.Contains(matrix[4].Error, "byte limit") ||
		calls.Load() != before+4 {
		t.Fatal("matrix budget ignored model count")
	}
	cases := make([]data, 5)
	for i, id := range []string{"one", "two", "three", "four", "five"} {
		cases[i] = data{"id": id, "grader": "non_empty", "variables": data{"x": strings.Repeat("a", 53)}}
	}
	got = rd[v1.EvalRunResponse](
		t,
		w("POST", gp+"/versions/3/evals/golden", data{"cases": cases}, "total-eval-limit"),
		200,
	)
	if got.Summary.LLMCalls != 4 || got.Summary.ErrorCount != 1 ||
		!strings.Contains(got.Summary.Results[4].Error, "byte limit") ||
		calls.Load() != before+8 {
		t.Fatal("case order or request budget ignored", got)
	}
}
