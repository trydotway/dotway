package computer

import (
	"errors"
	"fmt"
)

// semanticValueSource is one way a platform reader can obtain an element's
// value (Windows: ValuePattern, LegacyIAccessible, TextPattern). read reports
// supported=false, or an error wrapping ErrUnavailable, when the element does
// not offer that source.
type semanticValueSource struct {
	name string
	read func() (value string, supported bool, err error)
}

// firstSemanticValue (T1316) returns the first non-empty value in source
// order. Excel's Name Box and cells can expose an empty ValuePattern while
// LegacyIAccessible or TextPattern holds the text, so an empty value moves on
// to the next source; an empty value is returned only when every supported
// source is empty. Scope, password and context errors stop the chain at once:
// a later source must never be used to get around a refusal.
func firstSemanticValue(sources []semanticValueSource) (string, string, error) {
	supported, firstEmpty := false, ""
	for _, source := range sources {
		value, ok, err := source.read()
		if err != nil {
			if errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrScopeDenied) {
				continue
			}
			return "", source.name, err
		}
		if !ok {
			continue
		}
		if value != "" {
			return value, source.name, nil
		}
		if !supported {
			supported, firstEmpty = true, source.name
		}
	}
	if supported {
		return "", firstEmpty, nil
	}
	return "", "", fmt.Errorf("%w: the element exposes no readable value", ErrUnavailable)
}
