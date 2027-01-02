package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"dotway.dev/agent/internal/computer"
)

const semanticTTL = 30 * time.Second

type semanticBatch struct {
	actor      desktopActor
	owner      computer.Window
	query      computer.SemanticQuery
	epoch      uint64
	generation uint64
	expires    time.Time
	elements   map[string]computer.SemanticElement
}

func (v *visionRuntime) semanticOwner(ctx context.Context) (computer.Window, error) {
	if !v.scoped(ctx) {
		return computer.Window{}, computer.ErrUnavailable
	}
	w, err := v.scopedForeground(ctx)
	if err != nil {
		return computer.Window{}, err
	}
	if w.WindowID == "" || w.ScopeID == "" || w.PID <= 0 {
		return computer.Window{}, computer.ErrUncontrollableWindow
	}
	return w, nil
}

func (v *visionRuntime) semanticValidateElement(ctx context.Context, owner computer.Window, element computer.SemanticElement) error {
	if !computer.SameSemanticWindow(owner, element.Owner) || v.checkScope(ctx, element.Owner) != nil ||
		element.Bounds.Empty() || !element.Bounds.In(v.desktopCaptureRect(ctx, owner)) {
		return computer.ErrScopeDenied
	}
	return nil
}

func canonicalSemanticRole(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.NewReplacer("-", "_", " ", "_").Replace(value)
	switch value {
	case "combobox":
		return "combo_box"
	case "listitem":
		return "list_item"
	case "datagrid":
		return "data_grid"
	case "dataitem":
		return "data_item"
	default:
		return value
	}
}

func parseSemanticQuery(args map[string]any) (computer.SemanticQuery, error) {
	var q computer.SemanticQuery
	fields := map[string]*string{"role": &q.Role, "name": &q.Name, "automation_id": &q.AutomationID}
	for key, raw := range args {
		if key == "limit" || key == "max_depth" {
			continue
		}
		if key == "expected_window_id" {
			if _, err := semanticRef(raw); err != nil {
				return q, errors.New("expected_window_id must be a 32-character hexadecimal window identity")
			}
			continue
		}
		field, ok := fields[key]
		value, valid := raw.(string)
		if !ok || !valid || value == "" || len(value) > computer.SemanticMaxLabelBytes || !utf8.ValidString(value) {
			return q, errors.New("semantic selectors must be nonempty strings of at most 256 bytes")
		}
		if key == "role" {
			value = canonicalSemanticRole(value)
		}
		*field = value
	}
	if q.Role == "" && q.Name == "" && q.AutomationID == "" {
		return q, errors.New("provide a role, name or automation_id")
	}
	var err error
	if q.Limit, err = v2Int(args, "limit", 16, 1, computer.SemanticMaxResults); err != nil {
		return q, err
	}
	q.MaxDepth, err = v2Int(args, "max_depth", 6, 1, q.DepthLimit())
	return q, err
}

func semanticRef(raw any) (string, error) {
	value, _ := raw.(string)
	if len(value) != 32 {
		return "", errors.New("element_ref must be a 32-character reference")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("element_ref must be a 32-character hexadecimal reference")
	}
	return value, nil
}

func (v *visionRuntime) desktopFindElements(ctx context.Context, args map[string]any) (any, error) {
	reader, ok := v.backend.(computer.SemanticReader)
	if !ok || v.scopes == nil {
		return nil, fmt.Errorf("%w: semantic element provider is unavailable", computer.ErrUnavailable)
	}
	query, err := parseSemanticQuery(args)
	if err != nil {
		return nil, err
	}
	// A new search replaces the previous reference batch even on failure.
	// A failed or ambiguous re-discovery must not leave a prior field
	// reference usable as an accidental fallback.
	v.semantic = nil
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, desktopV2ScopeKey{}, true), query.Timeout())
	defer cancel()
	generation := v.scopes.Generation()
	owner, err := v.semanticOwner(ctx)
	if err != nil {
		return nil, err
	}
	if expected, _ := args["expected_window_id"].(string); expected != "" && owner.WindowID != expected {
		return nil, computer.ErrScopeDenied
	}
	actor, ok := desktopScope(ctx)
	if !ok {
		return nil, computer.ErrScopeDenied
	}
	batch := &semanticBatch{actor: actor, owner: owner, query: query, epoch: v.epoch, generation: generation,
		expires: time.Now().Add(semanticTTL), elements: make(map[string]computer.SemanticElement)}
	authorize := batch.authorization(ctx, v.scopes)
	if err := authorize(); err != nil {
		return nil, err
	}
	found, err := reader.FindElements(ctx, owner, query, authorize)
	if err != nil {
		return nil, err
	}
	if query.NarrowExactEdit() && len(found) > query.Limit {
		return nil, fmt.Errorf("%w: exact edit selector is ambiguous", computer.ErrUnavailable)
	}
	found = found[:min(len(found), query.Limit)]
	identities := make(map[string]int, len(found))
	valid := make([]computer.SemanticElement, 0, len(found))
	for _, item := range found {
		if !query.Matches(item) || v.semanticValidateElement(ctx, owner, item) != nil ||
			item.NativeID == "" || len(item.NativeID) > computer.SemanticMaxLabelBytes ||
			!validSemanticLabel(item.Name) || !validSemanticLabel(item.Role) || !validSemanticLabel(item.AutomationID) {
			if query.NarrowExactEdit() {
				return nil, computer.ErrScopeDenied
			}
			continue
		}
		identities[item.NativeID]++
		valid = append(valid, item)
	}
	rows := make([]map[string]any, 0, len(valid))
	for _, item := range valid {
		if identities[item.NativeID] != 1 {
			if query.NarrowExactEdit() {
				return nil, fmt.Errorf("%w: ambiguous semantic element identity", computer.ErrUnavailable)
			}
			continue
		}
		var seed [16]byte
		if _, err := rand.Read(seed[:]); err != nil {
			return nil, err
		}
		id := hex.EncodeToString(seed[:])
		batch.elements[id] = item
		rows = append(rows, map[string]any{"element_ref": id, "role": item.Role, "name": item.Name,
			"automation_id": item.AutomationID, "bounds": computer.BoundsOf(item.Bounds), "can_invoke": item.CanInvoke})
	}
	if err := v.semanticRecheck(ctx, batch); err != nil {
		return nil, err
	}
	v.semantic = batch
	return semanticResult(map[string]any{"elements": rows, "state_epoch": v.epoch})
}

// semanticResult puts the data in the text block too. Some clients, Claude among
// them, show the model only that block.
func semanticResult(data map[string]any) (any, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return desktopResult(string(raw), data), nil
}

var errStaleSemantic = errors.New("STALE_ELEMENT: find the element again in the current application")

func validSemanticLabel(text string) bool {
	return len(text) <= computer.SemanticMaxLabelBytes && utf8.ValidString(text)
}

// A read worker can outlive the vision call. Check only immutable bindings
// and the concurrent grant store in the worker, never the vision runtime.
func (batch *semanticBatch) authorization(ctx context.Context, grants desktopGrants) func() error {
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if grants == nil || !time.Now().Before(batch.expires) || batch.generation != grants.Generation() {
			return errStaleSemantic
		}
		if !grants.Allows(batch.owner.ScopeID) {
			return computer.ErrScopeDenied
		}
		if batch.generation != grants.Generation() {
			return errStaleSemantic
		}
		return ctx.Err()
	}
}

func (v *visionRuntime) semanticRecheck(ctx context.Context, batch *semanticBatch) error {
	actor, ok := desktopScope(ctx)
	if !ok || batch.actor != actor || batch.epoch != v.epoch {
		return errStaleSemantic
	}
	authorize := batch.authorization(ctx, v.scopes)
	if err := authorize(); err != nil {
		return err
	}
	current, err := v.semanticOwner(ctx)
	if err != nil {
		return err
	}
	if !computer.SameSemanticWindow(current, batch.owner) {
		return errStaleSemantic
	}
	return authorize()
}

func (v *visionRuntime) semanticElement(ctx context.Context, reference string) (*semanticBatch, computer.SemanticElement, error) {
	batch := v.semantic
	if batch == nil {
		return nil, computer.SemanticElement{}, errStaleSemantic
	}
	if err := v.semanticRecheck(ctx, batch); err != nil {
		return nil, computer.SemanticElement{}, err
	}
	element, ok := batch.elements[reference]
	if !ok {
		return nil, element, errStaleSemantic
	}
	return batch, element, nil
}

func (v *visionRuntime) readSemanticValue(ctx context.Context, reference string, expected *computer.Window, region *image.Rectangle) (string, error) {
	reader, ok := v.backend.(computer.SemanticReader)
	if !ok || v.scopes == nil {
		return "", fmt.Errorf("%w: semantic value provider is unavailable", computer.ErrUnavailable)
	}
	timeout := computer.SemanticTimeout
	if v.semantic != nil {
		timeout = v.semantic.query.Timeout()
	}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, desktopV2ScopeKey{}, true), timeout)
	defer cancel()
	batch, element, err := v.semanticElement(ctx, reference)
	if err != nil {
		return "", err
	}
	if batch.query.NarrowExactEdit() && len(batch.elements) != 1 {
		return "", fmt.Errorf("%w: exact edit selector is ambiguous", computer.ErrUnavailable)
	}
	if expected != nil && !computer.SameSemanticWindow(batch.owner, *expected) {
		return "", errStaleSemantic
	}
	if region != nil && (!region.In(v.desktopCaptureRect(ctx, batch.owner)) || !element.Bounds.In(*region)) {
		return "", computer.ErrScopeDenied
	}
	authorize := batch.authorization(ctx, v.scopes)
	value, err := reader.ReadElement(ctx, batch.owner, batch.query, element, authorize)
	if err != nil {
		return "", err
	}
	if err := authorize(); err != nil {
		return "", err
	}
	if err := v.semanticValidateElement(ctx, batch.owner, value.Element); err != nil {
		return "", err
	}
	if !element.SameTarget(value.Element) {
		return "", errStaleSemantic
	}
	if err := v.semanticRecheck(ctx, batch); err != nil {
		return "", err
	}
	if len(value.Text) > computer.SemanticMaxValueBytes || !utf8.ValidString(value.Text) {
		return "", errors.New("semantic value exceeds the text limit")
	}
	return value.Text, nil
}

func (v *visionRuntime) desktopReadValue(ctx context.Context, args map[string]any) (any, error) {
	if len(args) != 1 {
		return nil, errors.New("read_value requires only element_ref")
	}
	reference, err := semanticRef(args["element_ref"])
	if err != nil {
		return nil, err
	}
	value, err := v.readSemanticValue(ctx, reference, nil, nil)
	if err != nil {
		return nil, err
	}
	return semanticResult(map[string]any{"value": value, "state_epoch": v.epoch})
}

type semanticTextCondition struct {
	ref    string
	region image.Rectangle
	text   string
}

func parseSemanticTextCondition(raw any) (semanticTextCondition, error) {
	var condition semanticTextCondition
	fields, ok := raw.(map[string]any)
	if !ok || len(fields) != 3 {
		return condition, errors.New("text_in_region requires rect, element_ref and text")
	}
	var err error
	condition.region, err = parseRegion(fields["rect"])
	if err != nil {
		return condition, err
	}
	condition.ref, err = semanticRef(fields["element_ref"])
	if err != nil {
		return condition, err
	}
	condition.text, _ = fields["text"].(string)
	if condition.text == "" || !validSemanticLabel(condition.text) || strings.ContainsRune(condition.text, 0) {
		return condition, errors.New("text_in_region requires nonempty UTF-8 text of at most 256 bytes without NUL")
	}
	return condition, nil
}

func (v *visionRuntime) waitForSemanticText(ctx context.Context, window computer.Window, condition semanticTextCondition) error {
	for {
		text, err := v.readSemanticValue(ctx, condition.ref, &window, &condition.region)
		if err != nil {
			return err
		}
		if strings.Contains(text, condition.text) {
			return ctx.Err()
		}
		if err := sleepCtx(ctx, defaultSettle.Interval); err != nil {
			return err
		}
	}
}

type semanticCondition struct {
	ref     string
	value   string
	pattern *regexp.Regexp
}

func parseSemanticCondition(kind string, raw any) (semanticCondition, error) {
	var condition semanticCondition
	key := "value"
	if kind == "value_matches" {
		key = "pattern"
	}
	fields, ok := raw.(map[string]any)
	if !ok || len(fields) != 2 {
		return condition, fmt.Errorf("%s requires element_ref and %s", kind, key)
	}
	var err error
	condition.ref, err = semanticRef(fields["element_ref"])
	if err != nil {
		return condition, err
	}
	condition.value, ok = fields[key].(string)
	if !ok || len(condition.value) > computer.SemanticMaxValueBytes || !utf8.ValidString(condition.value) {
		return condition, errors.New("invalid semantic comparison text")
	}
	if kind == "value_matches" {
		if len(condition.value) == 0 || len(condition.value) > 256 {
			return condition, errors.New("semantic pattern must contain 1–256 bytes")
		}
		condition.pattern, err = regexp.Compile(condition.value)
		if err != nil {
			return condition, errors.New("invalid semantic pattern")
		}
	}
	return condition, nil
}

func (r *v2Run) dispatchSemanticInvoke(i int, ref string, started time.Time) bool {
	invoker, ok := r.v.backend.(computer.SemanticInvoker)
	if !ok || !r.v.scoped(r.ctx) {
		return r.blockedFromPrecheck(i, computer.ErrUnavailable, started, false)
	}
	ctx, cancel := context.WithTimeout(r.ctx, computer.SemanticTimeout)
	defer cancel()
	batch, element, err := r.v.semanticElement(ctx, ref)
	if err != nil {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	if !element.CanInvoke || !r.inScope(batch.owner) {
		return r.blockedFromPrecheck(i, computer.ErrScopeDenied, started, false)
	}
	authorized := false
	err = invoker.InvokeElement(ctx, batch.owner, batch.query, element.NativeID, func(target computer.SemanticElement) error {
		if err := r.v.semanticRecheck(ctx, batch); err != nil {
			return err
		}
		if err := r.v.semanticValidateElement(ctx, batch.owner, target); err != nil {
			return err
		}
		if !element.SameTarget(target) || !target.CanInvoke {
			return errStaleSemantic
		}
		if err := r.v.semanticRecheck(ctx, batch); err != nil {
			return err
		}
		authorized = true
		return nil
	})
	if !authorized {
		if err == nil {
			err = computer.ErrScopeDenied
		}
		return r.blockedFromPrecheck(i, err, started, false)
	}
	if errors.Is(err, computer.ErrInputNotSent) {
		return r.blockedFromPrecheck(i, err, started, false)
	}
	r.v.invalidateFrame()
	r.markEffect(i)
	if err != nil {
		r.stop(i, phaseUnknown, "outcome_unknown", desktopScopeCode(err, ctxCode(err)), err, started)
		return false
	}
	return true
}
