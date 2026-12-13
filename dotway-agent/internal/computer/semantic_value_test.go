package computer

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func valueSource(name, value string, supported bool, err error, calls *[]string) semanticValueSource {
	return semanticValueSource{name: name, read: func() (string, bool, error) {
		*calls = append(*calls, name)
		return value, supported, err
	}}
}

func TestFirstSemanticValueFallsBackPastEmptyAndMissingSources(t *testing.T) {
	var calls []string
	missing := fmt.Errorf("%w: no ValuePattern", ErrUnavailable)
	value, source, err := firstSemanticValue([]semanticValueSource{
		valueSource("value", "", true, nil, &calls),
		valueSource("legacy", "", false, missing, &calls),
		valueSource("text", "=SUM(B4:B9)", true, nil, &calls),
	})
	if err != nil || value != "=SUM(B4:B9)" || source != "text" || len(calls) != 3 {
		t.Fatalf("value=%q source=%q err=%v calls=%v", value, source, err, calls)
	}
}

func TestFirstSemanticValueStopsAtFirstValue(t *testing.T) {
	var calls []string
	value, source, err := firstSemanticValue([]semanticValueSource{
		valueSource("value", "B10", true, nil, &calls),
		valueSource("legacy", "other", true, nil, &calls),
	})
	if err != nil || value != "B10" || source != "value" || len(calls) != 1 {
		t.Fatalf("value=%q source=%q err=%v calls=%v", value, source, err, calls)
	}
}

func TestFirstSemanticValueRefusalsAreFinal(t *testing.T) {
	for _, refusal := range []error{ErrScopeDenied, fmt.Errorf("%w and %w", ErrScopeDenied, ErrUnavailable), context.DeadlineExceeded, errors.New("password element")} {
		var calls []string
		_, _, err := firstSemanticValue([]semanticValueSource{
			valueSource("value", "", false, refusal, &calls),
			valueSource("legacy", "secret", true, nil, &calls),
		})
		if err == nil || len(calls) != 1 {
			t.Fatalf("refusal %v fell through to a later source: err=%v calls=%v", refusal, err, calls)
		}
	}
}

func TestFirstSemanticValueEmptyAndUnsupported(t *testing.T) {
	var calls []string
	value, source, err := firstSemanticValue([]semanticValueSource{
		valueSource("value", "", true, nil, &calls),
		valueSource("legacy", "", true, nil, &calls),
	})
	if err != nil || value != "" || source != "value" {
		t.Fatalf("an empty but supported value must be returned as empty: %q %q %v", value, source, err)
	}
	_, _, err = firstSemanticValue([]semanticValueSource{valueSource("value", "", false, nil, &calls)})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no supported source must be unavailable: %v", err)
	}
}
