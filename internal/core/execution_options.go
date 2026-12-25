package core

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg" // Register JPEG configuration decoding.
	_ "image/png"  // Register PNG configuration decoding.
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"unicode"
)

const (
	SkipCondition         = "CONDITION"
	SkipDependency        = "DEPENDENCY"
	MaxIterations         = 100
	MaxWorkflowIterations = 2000
	MaxImages             = 2
	MaxImageBytes         = 256 * 1024
	MaxImageFileBytes     = 5 * 1024 * 1024
	MaxImageDimension     = 1024
	MaxApprovalTTL        = 7 * 24 * 60 * 60 * 1000 // 7 days in ms
)

type ActionPolicy struct {
	Category       string `json:"category" yaml:"category"`
	Operation      string `json:"operation,omitempty" yaml:"operation,omitempty"`
	Destination    string `json:"destination,omitempty" yaml:"destination,omitempty"`
	Scope          string `json:"scope,omitempty" yaml:"scope,omitempty"`
	IdempotencyKey string `json:"idempotencyKey,omitempty" yaml:"idempotency_key,omitempty"`
	ApprovalTTLMs  int64  `json:"approvalTtlMs,omitempty" yaml:"approval_ttl_ms,omitempty"`
}

type ModelRoutingPolicy struct {
	ConnectionID         string   `json:"connectionId,omitempty" yaml:"connection_id,omitempty"`
	RequiredCapabilities []string `json:"requiredCapabilities,omitempty" yaml:"required_capabilities,omitempty"`
	Privacy              string   `json:"privacy,omitempty" yaml:"privacy,omitempty"`
	MaxLatencyMs         int      `json:"maxLatencyMs,omitempty" yaml:"max_latency_ms,omitempty"`
	MaxCostPer1kUSD      float64  `json:"maxCostPer1kUsd,omitempty" yaml:"max_cost_per_1k_usd,omitempty"`
	Prefer               string   `json:"prefer,omitempty" yaml:"prefer,omitempty"`
	AllowFallback        bool     `json:"allowFallback,omitempty" yaml:"allow_fallback,omitempty"`
}

func (p *ModelRoutingPolicy) Validate() error {
	if p == nil {
		return nil
	}
	switch p.Privacy {
	case "", "standard", "enterprise_zero_retention", "local_only":
	default:
		return fmt.Errorf("invalid privacy tier %q", p.Privacy)
	}
	switch p.Prefer {
	case "", "cost", "latency", "privacy":
	default:
		return fmt.Errorf("invalid routing preference %q", p.Prefer)
	}
	if p.MaxLatencyMs < 0 || p.MaxCostPer1kUSD < 0 {
		return fmt.Errorf("maxLatencyMs and maxCostPer1kUsd must be non-negative")
	}
	for _, capName := range p.RequiredCapabilities {
		switch strings.ToLower(strings.TrimSpace(capName)) {
		case "tools", "vision", "streaming", "json", "local", "image_generation", "audio_transcription", "speech_synthesis":
		default:
			return fmt.Errorf("unknown required capability %q", capName)
		}
	}
	return nil
}

type DecisionReviewer struct {
	ID           string `json:"id,omitempty" yaml:"id,omitempty"`
	AgentID      string `json:"agentId,omitempty" yaml:"agent_id,omitempty"`
	ConnectionID string `json:"connectionId,omitempty" yaml:"connection_id,omitempty"`
	Provider     string `json:"provider,omitempty" yaml:"provider,omitempty"`
	Model        string `json:"model,omitempty" yaml:"model,omitempty"`
	Version      string `json:"version,omitempty" yaml:"version,omitempty"`
}

type DecisionSpec struct {
	Kind          string             `json:"kind" yaml:"kind"`
	Labels        []string           `json:"labels,omitempty" yaml:"labels,omitempty"`
	Question      string             `json:"question,omitempty" yaml:"question,omitempty"`
	Backend       string             `json:"backend,omitempty" yaml:"backend,omitempty"`
	MinConfidence float64            `json:"minConfidence,omitempty" yaml:"min_confidence,omitempty"`
	AllowAbstain  bool               `json:"allowAbstain,omitempty" yaml:"allow_abstain,omitempty"`
	OnInvalid     string             `json:"onInvalid,omitempty" yaml:"on_invalid,omitempty"`
	Reviewers     []DecisionReviewer `json:"reviewers,omitempty" yaml:"reviewers,omitempty"`
	OnDisagree    string             `json:"onDisagree,omitempty" yaml:"on_disagree,omitempty"`
}

func (d *DecisionSpec) Validate() error {
	if d == nil {
		return nil
	}
	if d.Backend != "" {
		if len(d.Backend) > 64 {
			return fmt.Errorf("decision backend name must be at most 64 characters")
		}
		for i, r := range d.Backend {
			ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || (i > 0 && (r == '_' || r == '-' || r == '.'))
			if !ok {
				return fmt.Errorf("invalid decision backend name %q", d.Backend)
			}
		}
	}
	switch d.Kind {
	case "bool":
		if len(d.Labels) > 0 {
			return fmt.Errorf("bool decision must not define labels")
		}
	case "enum":
		if len(d.Labels) == 0 || len(d.Labels) > 64 {
			return fmt.Errorf("enum decision requires 1 to 64 unique labels")
		}
		seen := make(map[string]bool, len(d.Labels))
		for _, lbl := range d.Labels {
			trimmed := strings.TrimSpace(lbl)
			if trimmed == "" || seen[trimmed] || strings.EqualFold(trimmed, "ABSTAIN") {
				return fmt.Errorf("invalid or duplicate decision label %q", lbl)
			}
			seen[trimmed] = true
		}
	default:
		return fmt.Errorf("decision kind must be bool or enum")
	}
	if d.MinConfidence < 0 || d.MinConfidence > 1 {
		return fmt.Errorf("minConfidence must be between 0 and 1")
	}
	switch d.OnInvalid {
	case "", "fail", "abstain", "review":
	default:
		return fmt.Errorf("onInvalid must be fail, abstain, or review")
	}
	switch d.OnDisagree {
	case "", "review", "abstain", "fail":
	default:
		return fmt.Errorf("onDisagree must be review, abstain, or fail")
	}
	if len(d.Reviewers) > 8 {
		return fmt.Errorf("at most 8 reviewers are supported")
	}
	for _, r := range d.Reviewers {
		if r.AgentID == "" && r.ConnectionID == "" && (r.Provider == "" || r.Model == "") {
			return fmt.Errorf("reviewer must specify agentId, connectionId, or provider+model")
		}
	}
	return nil
}

type ExecutionOptions struct {
	Credential  string              `json:"credential,omitempty" yaml:"credential,omitempty"`
	ModelPolicy *ModelRoutingPolicy `json:"modelPolicy,omitempty" yaml:"model_policy,omitempty"`
	Decision    *DecisionSpec       `json:"decision,omitempty" yaml:"decision,omitempty"`
	Action      *ActionPolicy       `json:"action,omitempty" yaml:"action,omitempty"`
	When        *BranchCondition    `json:"when,omitempty" yaml:"when,omitempty"`
	Join        string              `json:"join,omitempty" yaml:"join,omitempty"`
	ForEach     *Iteration          `json:"forEach,omitempty" yaml:"for_each,omitempty"`
	Context     *ContextBudget      `json:"context,omitempty" yaml:"context,omitempty"`
	Recall      *RecallOptions      `json:"recall,omitempty" yaml:"recall,omitempty"`
	Images      []ImageInput        `json:"images,omitempty" yaml:"images,omitempty"`
}

// RecallOptions opts an agent task into durable memory or authorized knowledge context.
type RecallOptions struct {
	Memory      bool   `json:"memory,omitempty" yaml:"memory,omitempty"`
	Knowledge   bool   `json:"knowledge,omitempty" yaml:"knowledge,omitempty"`
	ConnectorID string `json:"connectorId,omitempty" yaml:"connector_id,omitempty"`
}

type OutputReference struct {
	TaskID string   `json:"taskId" yaml:"task_id"`
	Path   []string `json:"path,omitempty" yaml:"path,omitempty"`
}

type BranchCondition struct {
	Source   OutputReference `json:"source" yaml:"source"`
	Operator string          `json:"operator" yaml:"operator"`
	Value    any             `json:"value,omitempty" yaml:"value,omitempty"`
}

type Iteration struct {
	Source OutputReference `json:"source" yaml:"source"`
	Limit  int             `json:"limit" yaml:"limit"`
}

type ContextBudget struct {
	WindowTokens    int `json:"windowTokens,omitempty" yaml:"window_tokens,omitempty"`
	MaxOutputTokens int `json:"maxOutputTokens,omitempty" yaml:"max_output_tokens,omitempty"`
}

type ImageInput struct {
	MIMEType string      `json:"mimeType,omitempty" yaml:"mime_type,omitempty"`
	Base64   string      `json:"base64,omitempty" yaml:"base64,omitempty"`
	File     *FileHandle `json:"file,omitempty" yaml:"file,omitempty"`
}

func (o *ExecutionOptions) Clone() *ExecutionOptions {
	if o == nil {
		return nil
	}
	copy := *o
	if len(o.Images) > 0 {
		copy.Images = make([]ImageInput, len(o.Images))
		for i, img := range o.Images {
			if img.File != nil {
				fh := *img.File
				img.File = &fh
			}
			copy.Images[i] = img
		}
	}
	if o.ModelPolicy != nil {
		mp := *o.ModelPolicy
		mp.RequiredCapabilities = DeepCopyStringSlice(mp.RequiredCapabilities)
		copy.ModelPolicy = &mp
	}
	if o.Decision != nil {
		dec := *o.Decision
		dec.Labels = DeepCopyStringSlice(dec.Labels)
		if len(o.Decision.Reviewers) > 0 {
			dec.Reviewers = append([]DecisionReviewer(nil), o.Decision.Reviewers...)
		}
		copy.Decision = &dec
	}
	if o.Action != nil {
		action := *o.Action
		copy.Action = &action
	}
	if o.When != nil {
		when := *o.When
		when.Source.Path = DeepCopyStringSlice(when.Source.Path)
		copy.When = &when
	}
	if o.ForEach != nil {
		each := *o.ForEach
		each.Source.Path = DeepCopyStringSlice(each.Source.Path)
		copy.ForEach = &each
	}
	if o.Context != nil {
		budget := *o.Context
		copy.Context = &budget
	}
	if o.Recall != nil {
		recall := *o.Recall
		copy.Recall = &recall
	}
	return &copy
}

func (o *ExecutionOptions) Validate(dependencies map[string]bool) error {
	if o == nil {
		return nil
	}
	if o.ModelPolicy != nil {
		if err := o.ModelPolicy.Validate(); err != nil {
			return fmt.Errorf("modelPolicy: %w", err)
		}
	}
	if o.Decision != nil {
		if err := o.Decision.Validate(); err != nil {
			return fmt.Errorf("decision: %w", err)
		}
	}
	if o.Action != nil {
		if err := o.Action.Validate(); err != nil {
			return fmt.Errorf("action: %w", err)
		}
	}
	switch o.Join {
	case "", "all", "any":
	default:
		return fmt.Errorf("join must be all or any")
	}
	if o.Join == "any" && len(dependencies) == 0 {
		return fmt.Errorf("join any requires a dependency")
	}
	if o.When != nil {
		if err := o.When.Source.validate(dependencies); err != nil {
			return fmt.Errorf("when: %w", err)
		}
		switch o.When.Operator {
		case "exists", "not_exists":
			if o.When.Value != nil {
				return fmt.Errorf("operator %s does not take a value", o.When.Operator)
			}
		case "equals", "not_equals":
			if _, err := scalarJSON(o.When.Value); err != nil {
				return fmt.Errorf("when: %w", err)
			}
		default:
			return fmt.Errorf("unknown branch operator %q", o.When.Operator)
		}
	}
	if o.ForEach != nil {
		if err := o.ForEach.Source.validate(dependencies); err != nil {
			return fmt.Errorf("for_each: %w", err)
		}
		if o.ForEach.Limit < 1 || o.ForEach.Limit > MaxIterations {
			return fmt.Errorf("for_each limit must be between 1 and %d", MaxIterations)
		}
	}
	if limits := o.Context; limits != nil {
		if limits.WindowTokens < 0 || limits.WindowTokens > 2_000_000 || limits.MaxOutputTokens < 0 ||
			limits.MaxOutputTokens > 64_000 ||
			(limits.WindowTokens > 0 && limits.MaxOutputTokens >= limits.WindowTokens) {
			return fmt.Errorf("invalid context window or output budget")
		}
	}
	if len(o.Images) > MaxImages {
		return fmt.Errorf("at most %d inline images are allowed", MaxImages)
	}
	for index, picture := range o.Images {
		if err := picture.validate(); err != nil {
			return fmt.Errorf("image %d: %w", index+1, err)
		}
	}
	return nil
}

func (a ActionPolicy) Validate() error {
	switch a.Category {
	case "message", "file", "record", "publish", "spend":
	default:
		return fmt.Errorf("category must be message, file, record, publish or spend")
	}
	for name, value := range map[string]string{
		"operation":      a.Operation,
		"destination":    a.Destination,
		"scope":          a.Scope,
		"idempotencyKey": a.IdempotencyKey,
	} {
		if len(value) > 256 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return fmt.Errorf("%s must be at most 256 characters without control characters", name)
		}
	}
	if a.ApprovalTTLMs < 0 || a.ApprovalTTLMs > MaxApprovalTTL {
		return fmt.Errorf("approvalTtlMs must be between 0 and %d", MaxApprovalTTL)
	}
	return nil
}

func (ref OutputReference) validate(dependencies map[string]bool) error {
	if !dependencies[ref.TaskID] {
		return fmt.Errorf("source %q must be a direct dependency", ref.TaskID)
	}
	if len(ref.Path) > 32 {
		return fmt.Errorf("source path has too many components")
	}
	return nil
}

func (ref OutputReference) Lookup(output map[string]any) (any, bool) {
	var value any = output
	for _, key := range ref.Path {
		switch current := value.(type) {
		case map[string]any:
			var found bool
			value, found = current[key]
			if !found {
				return nil, false
			}
		default:
			list := reflect.ValueOf(value)
			if !list.IsValid() || (list.Kind() != reflect.Slice && list.Kind() != reflect.Array) {
				return nil, false
			}
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || index >= list.Len() {
				return nil, false
			}
			value = list.Index(index).Interface()
		}
	}
	return value, true
}

func (b BranchCondition) Matches(output map[string]any) (bool, error) {
	value, found := b.Source.Lookup(output)
	switch b.Operator {
	case "exists":
		return found, nil
	case "not_exists":
		return !found, nil
	}
	if !found {
		return false, nil
	}
	a, err := scalarJSON(value)
	if err != nil {
		return false, err
	}
	expected, err := scalarJSON(b.Value)
	if err != nil {
		return false, err
	}
	equal := string(a) == string(expected)
	// JSON numbers can be represented differently by a worker and a recovered run.
	if !equal && len(a) > 0 && len(expected) > 0 && numericJSON(a[0]) && numericJSON(expected[0]) {
		left, leftOK := new(big.Rat).SetString(string(a))
		right, rightOK := new(big.Rat).SetString(string(expected))
		equal = leftOK && rightOK && left.Cmp(right) == 0
	}
	if b.Operator == "not_equals" {
		return !equal, nil
	}
	return equal, nil
}

func numericJSON(first byte) bool {
	return first == '-' || (first >= '0' && first <= '9')
}

func scalarJSON(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || raw[0] == '[' || raw[0] == '{' {
		return nil, fmt.Errorf("branch comparison expects a JSON scalar")
	}
	return raw, nil
}

func (i Iteration) Items(output map[string]any) ([]any, error) {
	value, _ := i.Source.Lookup(output)
	list := reflect.ValueOf(value)
	if !list.IsValid() || (list.Kind() != reflect.Slice && list.Kind() != reflect.Array) {
		return nil, fmt.Errorf("for_each source must resolve to an array")
	}
	if list.Type().Elem().Kind() == reflect.Uint8 {
		return nil, fmt.Errorf("for_each source must resolve to a JSON array, not bytes")
	}
	if list.Len() > i.Limit {
		return nil, fmt.Errorf("for_each source has %d items, exceeding limit %d", list.Len(), i.Limit)
	}
	items := make([]any, list.Len())
	for index := range items {
		items[index] = list.Index(index).Interface()
	}
	return items, nil
}

func (i ImageInput) validate() error {
	if i.File != nil && i.Base64 != "" {
		return fmt.Errorf("image must specify either inline base64 or a file handle, not both")
	}
	if i.File != nil {
		if i.File.ID == "" || i.File.Version < 1 {
			return fmt.Errorf("image file handle requires id and version >= 1")
		}
		if i.MIMEType != "" && i.MIMEType != "image/jpeg" && i.MIMEType != "image/png" {
			return fmt.Errorf("only image/jpeg and image/png are supported")
		}
		return nil
	}
	if i.MIMEType != "image/jpeg" && i.MIMEType != "image/png" {
		return fmt.Errorf("only image/jpeg and image/png are supported")
	}
	if len(i.Base64) > base64.StdEncoding.EncodedLen(MaxImageBytes) || strings.ContainsAny(i.Base64, "\r\n") {
		return fmt.Errorf("invalid or oversized base64 image")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(i.Base64)
	if err != nil || len(raw) > MaxImageBytes {
		return fmt.Errorf("invalid or oversized base64 image")
	}
	info, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || "image/"+format != i.MIMEType {
		return fmt.Errorf("image bytes do not match MIME type")
	}
	if info.Width < 1 || info.Height < 1 || info.Width > MaxImageDimension || info.Height > MaxImageDimension {
		return fmt.Errorf("image dimensions must be between 1 and %d pixels per side", MaxImageDimension)
	}
	return nil
}
