package prompt

import (
	"bytes"
	"context"
	"regexp"
	"strings"

	"github.com/FlyTOmeLight/prompt-studio/pkg/promptspec"
	"github.com/santhosh-tekuri/jsonschema/v6"

	pv1 "github.com/FlyTOmeLight/prompt-studio/sdk/go/promptv1"
)

const evalCanceled = "Evaluation canceled"

type grader func(string) bool

func compileGrader(c pv1.GoldenEvalCase) (grader, error) {
	if (c.Grader == pv1.GraderContains || c.Grader == pv1.GraderRegex) && c.Expected == "" {
		return nil, invalid("contains and regex require a nonempty expected value")
	}
	switch c.Grader {
	case pv1.GraderExactMatch:
		return func(output string) bool {
			a, b := strings.TrimSpace(output), strings.TrimSpace(c.Expected)
			if c.CaseInsensitive {
				return strings.EqualFold(a, b)
			}
			return a == b
		}, nil
	case pv1.GraderContains:
		return func(output string) bool {
			if c.CaseInsensitive {
				return strings.Contains(strings.ToLower(output), strings.ToLower(c.Expected))
			}
			return strings.Contains(output, c.Expected)
		}, nil
	case pv1.GraderNonEmpty:
		return func(output string) bool { return strings.TrimSpace(output) != "" }, nil
	case pv1.GraderRegex:
		re, err := regexp.Compile(c.Expected)
		if err != nil {
			return nil, invalid("Invalid expected regular expression")
		}
		return re.MatchString, nil
	case pv1.GraderJSONSchema:
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(c.ExpectedSchema))
		compiler := jsonschema.NewCompiler()
		// Case schemas may reference their own definitions, never external files or URLs.
		compiler.UseLoader(jsonschema.SchemeURLLoader{})
		const uri = "https://prompt.invalid/expected.json"
		if err != nil || compiler.AddResource(uri, doc) != nil {
			return nil, invalid("Invalid expectedSchema")
		}
		schema, err := compiler.Compile(uri)
		if err != nil {
			return nil, invalid("Invalid expectedSchema")
		}
		return func(output string) bool {
			v, err := jsonschema.UnmarshalJSON(strings.NewReader(output))
			return err == nil && schema.Validate(v) == nil
		}, nil
	default:
		return nil, invalid("Unknown grader")
	}
}

func prepareCases(cases []pv1.GoldenEvalCase) ([]grader, error) {
	if len(cases) < 1 || len(cases) > 100 {
		return nil, invalid("Provide 1 to 100 cases")
	}
	seen := map[string]bool{}
	grades := make([]grader, len(cases))
	for i, c := range cases {
		if strings.TrimSpace(c.ID) == "" || strings.ContainsRune(c.ID, 0) || seen[c.ID] {
			return nil, invalid("Case IDs must be nonempty and unique")
		}
		seen[c.ID] = true
		grade, err := compileGrader(c)
		if err != nil {
			return nil, err
		}
		grades[i] = grade
	}
	return grades, nil
}

func (s *Service) gradeCases(
	ctx context.Context,
	v *pv1.ProjectVersion,
	cases []pv1.GoldenEvalCase,
	grades []grader,
	model pv1.PlaygroundModelSpec,
	budget *renderBudget,
	summary *pv1.EvalSummary,
) []pv1.EvalCaseResult {
	results := make([]pv1.EvalCaseResult, len(cases))
	inputs := make([][]promptspec.RenderedMessage, len(cases))
	attempted := make([]bool, len(cases))
	for i, c := range cases {
		results[i] = pv1.EvalCaseResult{ID: c.ID, Grader: c.Grader, Error: evalCanceled}
		if ctx.Err() != nil {
			continue
		}
		messages, _, err := budget.render(v.PromptPayload, c.Variables, c.Placeholders, c.UserInput, nil)
		if err != nil {
			results[i].Error = renderError(err)
			continue
		}
		inputs[i] = messages
	}
	s.parallel(ctx, len(cases), func(i int) {
		if inputs[i] == nil {
			return
		}
		res := &results[i]
		out, err := s.llm.Complete(ctx, model, inputs[i], v.PromptPayload.OutputSchema)
		attempted[i] = out.Attempted
		if err != nil {
			if out.Attempted {
				res.Error = pv1.CodeLLMUnavailable
			}
			return
		}
		res.Passed = grades[i](out.Output)
		res.Error = ""
		// Grade the complete output but bound the stored preview and exclude PostgreSQL's unsupported NUL.
		if len(out.Output) > 8192 {
			out.Output = strings.ToValidUTF8(out.Output[:8192], "") + "…"
		}
		res.Output = strings.ReplaceAll(out.Output, "\x00", "�")
	})
	for i, called := range attempted {
		if called {
			summary.LLMCalls++
			if results[i].Error == "" {
				summary.LLMSuccesses++
			}
		}
	}
	return results
}

func summarize(sum *pv1.EvalSummary, baseline []pv1.EvalCaseResult) string {
	var basePassed int
	var baseError, runtimeError bool
	for i := range sum.Results {
		result := &sum.Results[i]
		switch {
		case result.Error != "":
			sum.ErrorCount++
			runtimeError = runtimeError || result.Error == pv1.CodeLLMUnavailable ||
				result.Error == evalCanceled
		case result.Passed:
			sum.PassedCount++
		default:
			sum.FailedCount++
		}
		if baseline != nil {
			b := baseline[i]
			result.BaselinePassed, result.BaselineError = &b.Passed, b.Error
			if b.Passed {
				basePassed++
			}
			baseError = baseError || b.Error != ""
		}
	}
	total := float64(len(sum.Results))
	if total == 0 {
		return pv1.EvalStatusInsufficientEvidence
	}
	sum.PassRate = float64(sum.PassedCount) / total
	if baseline != nil {
		sum.BaselinePassRate = new(float64(basePassed) / total)
		sum.PassRateDelta = new(sum.PassRate - *sum.BaselinePassRate)
	}
	switch {
	case sum.PassedCount+sum.FailedCount == 0 && !runtimeError:
		// Every input failed to render. There was nothing to grade.
		return pv1.EvalStatusInsufficientEvidence
	case sum.ErrorCount > 0 || baseError:
		return pv1.EvalStatusError
	case sum.PassRate >= sum.PassThreshold:
		return pv1.EvalStatusPassed
	default:
		return pv1.EvalStatusFailed
	}
}
