package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	defaultApprovalTTL = 24 * time.Hour
	maxPreviewBytes    = 1024
	maxPreviewKeys     = 20
	maxPreviewString   = 160
	maxReasonLen       = 512
)

func redactPreviewURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return observer.RedactString(raw)
	}
	u.User = nil
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			lower := strings.ToLower(k)
			if strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
				strings.Contains(lower, "key") || strings.Contains(lower, "sig") ||
				strings.Contains(lower, "pass") || strings.Contains(lower, "auth") {
				q.Set(k, "[REDACTED]")
			}
		}
		u.RawQuery = q.Encode()
	}
	return observer.RedactString(u.String())
}

var (
	ErrApprovalExpired     = store.ErrApprovalExpired
	ErrApprovalInvalidated = fmt.Errorf("%w: action parameters changed after approval", store.ErrConflict)
	ErrOutcomeUncertain    = core.ErrActionOutcomeUncertain
	ErrNotApplied          = errors.New("action did not apply side effect")
)

type uncertainExternalReceipt struct {
	reference string
	message   string
}

func (e *uncertainExternalReceipt) Error() string { return ErrOutcomeUncertain.Error() + ": " + e.message }
func (e *uncertainExternalReceipt) Unwrap() error { return ErrOutcomeUncertain }

// SideEffectReconciler lets a worker verify whether an interrupted or ambiguous
// prior attempt actually applied its external or durable side effect.
type SideEffectReconciler interface {
	Reconcile(ctx context.Context, task *core.Task, inputs map[string]any, execCtx *ExecutionContext, effect store.ActionEffect) (applied bool, externalRef string, result map[string]any, err error)
}

type ActionDescriptor struct {
	ActionKey      string
	IdempotencyKey string
	Category       string
	Operation      string
	Destination    string
	Scope          string
	Preview        string
	ParamDigest    string
	RequestedBy    string
	ExpiresAt      *time.Time
	Governed       bool
}

func resolveRootRunID(ctx context.Context, s store.Store, runID string) string {
	if runID == "" {
		return ""
	}
	current := runID
	seen := map[string]bool{current: true}
	for range 64 {
		summary, err := s.GetRunSummary(ctx, current)
		if err != nil || summary.ParentID == "" || seen[summary.ParentID] {
			return current
		}
		seen[summary.ParentID] = true
		current = summary.ParentID
	}
	return current
}

func (e *Executor) describeAction(ctx context.Context, execCtx *ExecutionContext, workflow *core.Workflow, task *core.Task, inputs map[string]any, iteration *int) (ActionDescriptor, error) {
	ws := e.store.WorkspaceID()
	rootRunID := task.RunID
	requestedBy := ""
	if execCtx != nil {
		if execCtx.rootRunID != "" {
			rootRunID = execCtx.rootRunID
		}
		requestedBy = execCtx.requestedBy
	}
	desc := ActionDescriptor{
		Category:    "task",
		Operation:   task.Name,
		Destination: "workspace:" + ws + "/task/" + task.ID,
		Scope:       "workspace:" + ws,
		RequestedBy: requestedBy,
	}
	explicitKey := ""
	ttl := defaultApprovalTTL
	if task.Options != nil && task.Options.Action != nil {
		policy := task.Options.Action
		desc.Governed = true
		desc.Category = policy.Category
		if policy.Operation != "" {
			desc.Operation = policy.Operation
		}
		if policy.Destination != "" {
			desc.Destination = policy.Destination
		}
		if policy.Scope != "" {
			desc.Scope = policy.Scope
		} else {
			desc.Scope = "workspace:" + ws + ":action:" + policy.Category
		}
		explicitKey = policy.IdempotencyKey
		if policy.ApprovalTTLMs > 0 {
			ttl = time.Duration(policy.ApprovalTTLMs) * time.Millisecond
		}
	}

	previewData := sanitizeMap(task.Input, 0)
	digestPayload := map[string]any{
		"input": task.Input,
	}
	if deps, ok := inputs["dep_outputs"]; ok && (task.Options == nil || task.Options.Action == nil || task.Input["fromTask"] != nil) {
		if depMap, ok := deps.(map[string]any); ok && len(depMap) > 0 {
			// Include referenced dependency content in the digest for governed actions.
			if desc.Governed || task.Name == "file.create" || task.Name == "file.write" {
				digestPayload["dep_outputs"] = depMap
			}
		}
	}
	if iteration != nil {
		digestPayload["iteration_index"] = *iteration
		digestPayload["iteration_item"] = inputs["iteration_item"]
		previewData["iteration_index"] = *iteration
		previewData["iteration_item"] = sanitizeValue("", inputs["iteration_item"], 1)
	}

	isFileWrite := task.AgentID == "" && task.Provider == "" && (task.Name == "file.create" || task.Name == "file.write")
	if isFileWrite {
		desc.Governed = true
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":file:write"
		}
		mut, err := prepareFileMutation(ctx, e.store, task, inputs, execCtx, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if task.Name == "file.create" {
				desc.Destination = "workspace:" + ws + "/files"
			} else {
				desc.Destination = fmt.Sprintf("workspace:%s/files/%s@v%d", ws, mut.handle.ID, mut.expected+1)
			}
		}
		shaPrefix := mut.sha256Hex
		if len(shaPrefix) > 16 {
			shaPrefix = shaPrefix[:16]
		}
		previewData = map[string]any{
			"name":          mut.name,
			"mediaType":     mut.mediaType,
			"sizeBytes":     len(mut.data),
			"sha256Prefix":  shaPrefix,
			"targetFileId":  mut.handle.ID,
			"targetVersion": mut.expected + 1,
		}
		if mut.fromTask != "" {
			previewData["fromTask"] = mut.fromTask
		}
		digestPayload = map[string]any{
			"fileId":          mut.handle.ID,
			"expectedVersion": mut.expected,
			"name":            mut.name,
			"mediaType":       mut.mediaType,
			"size":            len(mut.data),
			"sha256":          mut.sha256Hex,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "sheets.update" || task.Name == "sheets.append" {
		desc.Governed = true
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "record"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":sheets:write"
		}
		sp, err := parseSheetsParams(task.Input, true)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "sheets:" + sp.SpreadsheetID + "/" + sp.Range
		}
		sampleCount := min(len(sp.Values), 3)
		sampleRows := make([][]any, sampleCount)
		for i := range sampleCount {
			row := make([]any, len(sp.Values[i]))
			for j, cell := range sp.Values[i] {
				row[j] = redactMemoryValue(cell)
			}
			sampleRows[i] = row
		}
		previewData = map[string]any{
			"connectorId":   sp.ConnectorID,
			"spreadsheetId": sp.SpreadsheetID,
			"range":         sp.Range,
			"rowCount":      len(sp.Values),
			"sampleRows":    sampleRows,
		}
		digestPayload = map[string]any{
			"connectorId":      sp.ConnectorID,
			"spreadsheetId":    sp.SpreadsheetID,
			"range":            sp.Range,
			"valueInputOption": sp.ValueInputOption,
			"values":           sp.Values,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "drive.mkdir" || task.Name == "drive.upload" || task.Name == "drive.delete" {
		desc.Governed = true
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":drive:write"
		}
		dp, err := parseDriveParams(task.Input, task.Name, ws)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if dp.DriveFileID != "" {
				desc.Destination = "drive:file/" + dp.DriveFileID
			} else if dp.Name != "" {
				desc.Destination = "drive:" + dp.Name
			} else {
				desc.Destination = "drive:file/" + dp.FileHandle.ID
			}
		}
		previewData = map[string]any{
			"connectorId": dp.ConnectorID,
			"name":        dp.Name,
			"parentId":    dp.ParentID,
			"driveFileId": dp.DriveFileID,
			"fileId":      dp.FileHandle.ID,
			"fileVersion": dp.FileHandle.Version,
		}
		digestPayload = map[string]any{
			"connectorId":  dp.ConnectorID,
			"name":         dp.Name,
			"parentId":     dp.ParentID,
			"driveFileId":  dp.DriveFileID,
			"expectedEtag": dp.ExpectedETag,
			"fileHandle":   dp.FileHandle,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "gmail.draft" || task.Name == "gmail.send" {
		desc.Governed = true
		gp, err := parseGmailParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = task.Name
			if task.Name == "gmail.send" {
				desc.Scope = "workspace:" + ws + ":gmail:send"
			} else {
				desc.Scope = "workspace:" + ws + ":gmail:compose"
			}
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "gmail:" + strings.Join(gp.To, ",")
		}
		bodyPreview := observer.RedactString(gp.Body)
		if len(bodyPreview) > maxPreviewString {
			bodyPreview = bodyPreview[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId": gp.ConnectorID,
			"to":          gp.To,
			"cc":          gp.CC,
			"bcc":         gp.BCC,
			"subject":     observer.RedactString(gp.Subject),
			"threadId":    gp.ThreadID,
			"bodyPreview": bodyPreview,
		}
		digestPayload = map[string]any{
			"connectorId": gp.ConnectorID,
			"to":          gp.To,
			"cc":          gp.CC,
			"bcc":         gp.BCC,
			"subject":     gp.Subject,
			"body":        gp.Body,
			"threadId":    gp.ThreadID,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "docs.create" || task.Name == "docs.edit" {
		desc.Governed = true
		dp, err := parseDocsParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":docs:write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if dp.DocumentID != "" {
				desc.Destination = "docs:" + dp.DocumentID
			} else {
				desc.Destination = "docs:create/" + dp.Title
			}
		}
		previewData = map[string]any{
			"connectorId":        dp.ConnectorID,
			"documentId":         dp.DocumentID,
			"title":              dp.Title,
			"requiredRevisionId": dp.RequiredRevisionID,
			"requestCount":       len(dp.Requests),
		}
		digestPayload = map[string]any{
			"connectorId":        dp.ConnectorID,
			"documentId":         dp.DocumentID,
			"title":              dp.Title,
			"requiredRevisionId": dp.RequiredRevisionID,
			"insertIndex":        dp.InsertIndex,
			"insertText":         dp.InsertText,
			"requests":           dp.Requests,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "calendar.create" || task.Name == "calendar.update" || task.Name == "calendar.cancel" {
		cp, err := parseCalendarParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if !cp.ProposeOnly {
			desc.Governed = true
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "record"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":calendar:write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if cp.EventID != "" {
				desc.Destination = "calendar:" + cp.CalendarID + "/events/" + cp.EventID
			} else {
				desc.Destination = "calendar:" + cp.CalendarID
			}
		}
		previewData = map[string]any{
			"connectorId": cp.ConnectorID,
			"calendarId":  cp.CalendarID,
			"eventId":     cp.EventID,
			"summary":     cp.Summary,
			"start":       cp.Start,
			"end":         cp.End,
			"timeZone":    cp.TimeZone,
			"attendees":   cp.Attendees,
			"sendUpdates": cp.SendUpdates,
		}
		digestPayload = map[string]any{
			"connectorId":  cp.ConnectorID,
			"calendarId":   cp.CalendarID,
			"eventId":      cp.EventID,
			"summary":      cp.Summary,
			"description":  cp.Description,
			"start":        cp.Start,
			"end":          cp.End,
			"timeZone":     cp.TimeZone,
			"attendees":    cp.Attendees,
			"sendUpdates":  cp.SendUpdates,
			"expectedEtag": cp.ExpectedETag,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "slack.post" || task.Name == "slack.notify_approval" {
		desc.Governed = true
		sp, err := parseSlackParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":slack:write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "slack:" + sp.Channel
		}
		textPreview := observer.RedactString(sp.Text)
		if len(textPreview) > maxPreviewString {
			textPreview = textPreview[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId": sp.ConnectorID,
			"channel":     sp.Channel,
			"threadTs":    sp.ThreadTS,
			"approvalId":  sp.ApprovalID,
			"textPreview": textPreview,
		}
		digestPayload = map[string]any{
			"connectorId": sp.ConnectorID,
			"channel":     sp.Channel,
			"threadTs":    sp.ThreadTS,
			"text":        sp.Text,
			"approvalId":  sp.ApprovalID,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "discord.post" || task.Name == "discord.notify_approval" {
		desc.Governed = true
		dp, err := parseDiscordParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":discord:write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if dp.GuildID != "" {
				desc.Destination = "discord:" + dp.GuildID + "/" + dp.ChannelID
			} else {
				desc.Destination = "discord:" + dp.ChannelID
			}
		}
		contentPreview := observer.RedactString(dp.Content)
		if len(contentPreview) > maxPreviewString {
			contentPreview = contentPreview[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId":      dp.ConnectorID,
			"guildId":          dp.GuildID,
			"channelId":        dp.ChannelID,
			"replyToMessageId": dp.ReplyToMessageID,
			"approvalId":       dp.ApprovalID,
			"contentPreview":   contentPreview,
		}
		digestPayload = map[string]any{
			"connectorId":      dp.ConnectorID,
			"guildId":          dp.GuildID,
			"channelId":        dp.ChannelID,
			"replyToMessageId": dp.ReplyToMessageID,
			"content":          dp.Content,
			"approvalId":       dp.ApprovalID,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "whatsapp.send_text" || task.Name == "whatsapp.send_template" {
		desc.Governed = true
		wp, err := parseWhatsAppParams(task.Input, task.Name)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":whatsapp:send"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "whatsapp:" + wp.PhoneNumberID + "/" + wp.To
		}
		bodyPreview := observer.RedactString(wp.Body)
		if len(bodyPreview) > maxPreviewString {
			bodyPreview = bodyPreview[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId":      wp.ConnectorID,
			"phoneNumberId":    wp.PhoneNumberID,
			"to":               wp.To,
			"replyToMessageId": wp.ReplyToMessageID,
			"templateName":     wp.TemplateName,
			"languageCode":     wp.LanguageCode,
			"bodyPreview":      bodyPreview,
		}
		digestPayload = map[string]any{
			"connectorId":      wp.ConnectorID,
			"phoneNumberId":    wp.PhoneNumberID,
			"to":               wp.To,
			"replyToMessageId": wp.ReplyToMessageID,
			"body":             wp.Body,
			"templateName":     wp.TemplateName,
			"languageCode":     wp.LanguageCode,
			"bodyParams":       wp.BodyParams,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "smtp.send" {
		desc.Governed = true
		sp, err := parseSMTPParams(task.Input)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = "smtp.send"
			desc.Scope = "workspace:" + ws + ":smtp:send"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "smtp:" + strings.Join(sp.To, ",")
		}
		bodyPreview := observer.RedactString(sp.Body)
		if len(bodyPreview) > maxPreviewString {
			bodyPreview = bodyPreview[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId": sp.ConnectorID,
			"from":        sp.From,
			"to":          sp.To,
			"cc":          sp.CC,
			"bcc":         sp.BCC,
			"subject":     sp.Subject,
			"bodyPreview": bodyPreview,
		}
		digestPayload = map[string]any{
			"connectorId": sp.ConnectorID,
			"smtpHost":    sp.Host,
			"smtpPort":    sp.Port,
			"from":        sp.From,
			"to":          sp.To,
			"cc":          sp.CC,
			"bcc":         sp.BCC,
			"subject":     sp.Subject,
			"body":        sp.Body,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "memory.write" || task.Name == "memory.delete" {
		desc.Governed = true
		if task.Name == "memory.write" {
			rec, expectedVersion, _, err := parseMemoryWriteParams(task.Input, task)
			if err != nil {
				return ActionDescriptor{}, err
			}
			if task.Options == nil || task.Options.Action == nil {
				desc.Category = "record"
				desc.Operation = "memory.write"
				desc.Scope = "workspace:" + ws + ":memory:" + rec.Scope
			}
			if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
				dest := "memory:" + rec.Scope
				if rec.ScopeID != "" {
					dest += "/" + rec.ScopeID
				}
				desc.Destination = dest + "/" + rec.Kind + "/" + rec.Key
			}
			previewData = map[string]any{
				"scope":           rec.Scope,
				"scopeId":         rec.ScopeID,
				"kind":            rec.Kind,
				"key":             rec.Key,
				"expectedVersion": expectedVersion,
				"tags":            rec.Tags,
			}
			digestPayload = map[string]any{
				"scope":           rec.Scope,
				"scopeId":         rec.ScopeID,
				"kind":            rec.Kind,
				"key":             rec.Key,
				"expectedVersion": expectedVersion,
				"data":            rec.Data,
				"tags":            rec.Tags,
			}
		} else {
			id, _ := task.Input["id"].(string)
			id = strings.TrimSpace(id)
			if task.Options == nil || task.Options.Action == nil {
				desc.Category = "record"
				desc.Operation = "memory.delete"
				desc.Scope = "workspace:" + ws + ":memory:delete"
			}
			if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
				desc.Destination = "memory:id/" + id
			}
			previewData = map[string]any{"id": id}
			digestPayload = map[string]any{"id": id}
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "knowledge.index" || task.Name == "knowledge.status" {
		desc.Governed = true
		if task.Name == "knowledge.index" {
			st, _ := task.Input["sourceType"].(string)
			sid, _ := task.Input["sourceId"].(string)
			rev, _ := task.Input["revision"].(string)
			title, _ := task.Input["title"].(string)
			if task.Options == nil || task.Options.Action == nil {
				desc.Category = "record"
				desc.Operation = "knowledge.index"
				desc.Scope = "workspace:" + ws + ":knowledge:write"
			}
			if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
				desc.Destination = "knowledge:" + strings.ToLower(strings.TrimSpace(st)) + "/" + strings.TrimSpace(sid)
			}
			previewData = map[string]any{
				"sourceType": st,
				"sourceId":   sid,
				"title":      observer.RedactString(title),
				"revision":   rev,
			}
			digestPayload = map[string]any{
				"sourceType":     st,
				"sourceId":       sid,
				"revision":       rev,
				"allowedMembers": task.Input["allowedMembers"],
				"allowedRoles":   task.Input["allowedRoles"],
				"text":           task.Input["text"],
				"rows":           task.Input["rows"],
				"fileHandle":     task.Input["fileHandle"],
			}
		} else {
			docID, _ := task.Input["documentId"].(string)
			status, _ := task.Input["status"].(string)
			if task.Options == nil || task.Options.Action == nil {
				desc.Category = "record"
				desc.Operation = "knowledge.status"
				desc.Scope = "workspace:" + ws + ":knowledge:write"
			}
			if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
				desc.Destination = "knowledge:doc/" + strings.TrimSpace(docID)
			}
			previewData = map[string]any{"documentId": docID, "status": status}
			digestPayload = map[string]any{"documentId": docID, "status": status}
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "research.collect" {
		desc.Governed = true
		rp, err := parseResearchParams(task.Input)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "record"
			desc.Operation = "research.collect"
			desc.Scope = "workspace:" + ws + ":research:collect"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if len(rp.AllowedHosts) > 0 {
				desc.Destination = "research:" + strings.Join(rp.AllowedHosts, ",")
			} else {
				desc.Destination = "research:inline"
			}
		}
		previewData = map[string]any{
			"allowedHosts":  rp.AllowedHosts,
			"sourceCount":   len(rp.Sources),
			"inlineCount":   len(rp.InlineRecords),
			"dataUse":       rp.DataUse,
			"storeInMemory": rp.StoreInMemory,
			"exportFormat":  rp.ExportFormat,
		}
		digestPayload = map[string]any{
			"allowedHosts":  rp.AllowedHosts,
			"sources":       rp.Sources,
			"dataUse":       rp.DataUse,
			"storeInMemory": rp.StoreInMemory,
			"exportFormat":  rp.ExportFormat,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "crm.upsert" {
		desc.Governed = true
		cp, err := parseCRMParams(task.Input, "crm.upsert")
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "record"
			desc.Operation = "crm.upsert"
			desc.Scope = "workspace:" + ws + ":crm:write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			key := cp.Email
			if cp.ContactID != "" {
				key = cp.ContactID
			}
			desc.Destination = "crm:contact/" + key
		}
		cleanFields, _ := redactMemoryValue(cp.Fields).(map[string]any)
		previewData = map[string]any{
			"connectorId":  cp.ConnectorID,
			"contactId":    cp.ContactID,
			"email":        cp.Email,
			"expectedEtag": cp.ExpectedETag,
			"fields":       cleanFields,
		}
		digestPayload = map[string]any{
			"connectorId":  cp.ConnectorID,
			"contactId":    cp.ContactID,
			"email":        cp.Email,
			"expectedEtag": cp.ExpectedETag,
			"fields":       cp.Fields,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "social.publish" {
		desc.Governed = true
		sp, err := parseSocialParams(task.Input, true)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "message"
			desc.Operation = "social.publish"
			desc.Scope = "workspace:" + ws + ":social:" + sp.Platform + ":write"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "social:" + sp.Platform + "/" + sp.Surface
		}
		txtPrev := observer.RedactString(sp.Text)
		if len(txtPrev) > maxPreviewString {
			txtPrev = txtPrev[:maxPreviewString] + "…"
		}
		previewData = map[string]any{
			"connectorId": sp.ConnectorID,
			"platform":    sp.Platform,
			"surface":     sp.Surface,
			"replyToId":   sp.ReplyToID,
			"textPreview": txtPrev,
		}
		digestPayload = map[string]any{
			"connectorId": sp.ConnectorID,
			"platform":    sp.Platform,
			"surface":     sp.Surface,
			"replyToId":   sp.ReplyToID,
			"text":        sp.Text,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "a2a.invoke" {
		desc.Governed = true
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "publish"
			desc.Scope = "workspace:" + ws + ":a2a"
		}
		a2aInput := governedTaskInput(task, inputs)
		if endpoint, ok := a2aInput["endpoint"].(string); ok && (task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "") {
			desc.Destination = redactPreviewURL(endpoint)
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
		}
		digestPayload["input"] = a2aInput
		previewData = sanitizeMap(a2aInput, 0)
	} else if task.Name == "automation.invoke" {
		desc.Governed = true
		ap, err := parseAutomationParams(governedTaskInput(task, inputs))
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "publish"
			desc.Operation = "automation.invoke"
			desc.Scope = "workspace:" + ws + ":automation:" + ap.Provider
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "automation:" + ap.Provider
		}
		cleanPayload, _ := redactMemoryValue(ap.Payload).(map[string]any)
		previewData = map[string]any{
			"provider":      ap.Provider,
			"webhookUrl":    redactPreviewURL(ap.WebhookURL),
			"correlationId": ap.CorrelationID,
			"callbackUrl":   redactPreviewURL(ap.CallbackURL),
			"connectorId":   ap.ConnectorID,
			"payload":       cleanPayload,
		}
		digestPayload = map[string]any{
			"provider":      ap.Provider,
			"webhookUrl":    ap.WebhookURL,
			"correlationId": ap.CorrelationID,
			"callbackUrl":   ap.CallbackURL,
			"connectorId":   ap.ConnectorID,
			"allowedHosts":  ap.AllowedHosts,
			"payload":       ap.Payload,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "sandbox.run" {
		desc.Governed = true
		sandboxInput := governedTaskInput(task, inputs)
		sp, err := parseSandboxParams(sandboxInput)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "record"
			desc.Operation = "sandbox.run"
			desc.Scope = "workspace:" + ws + ":sandbox:" + sp.Kind
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if sp.WorkerID != "" {
				desc.Destination = "sandbox:worker/" + sp.WorkerID
			} else {
				desc.Destination = "sandbox:" + sp.Kind
			}
		}
		previewData = map[string]any{
			"kind":                sp.Kind,
			"workerId":            sp.WorkerID,
			"fixtureUrl":          redactPreviewURL(sp.FixtureURL),
			"method":              sp.Method,
			"action":              sp.Action,
			"allowedHosts":        sp.AllowedHosts,
			"allowHighRiskWrites": sp.AllowHighRiskWrites,
		}
		digestPayload = map[string]any{
			"kind":                sp.Kind,
			"workerId":            sp.WorkerID,
			"fixtureUrl":          sp.FixtureURL,
			"method":              sp.Method,
			"action":              sp.Action,
			"allowedHosts":        sp.AllowedHosts,
			"allowHighRiskWrites": sp.AllowHighRiskWrites,
		}
		if sp.WorkerID != "" && sp.FixtureURL == "" {
			workerInput, err := sanitizeWorkerInput(sandboxInput)
			if err != nil {
				return ActionDescriptor{}, err
			}
			digestPayload["workerInput"] = workerInput
			previewData["workerInput"] = sanitizeMap(workerInput, 0)
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "document.extract" || task.Name == "document.convert" || task.Name == "document.ocr" || task.Name == "video.process" {
		desc.Governed = true
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = task.Name
			desc.Scope = "workspace:" + ws + ":media:process"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			desc.Destination = "workspace:" + ws + "/files/" + task.Name
		}
		previewData = sanitizeMap(task.Input, 0)
		digestPayload = map[string]any{
			"operation":        task.Name,
			"file":             task.Input["file"],
			"fileFromTask":     task.Input["fileFromTask"],
			"targetFormat":     task.Input["targetFormat"],
			"ocrFallback":      task.Input["ocrFallback"],
			"language":         task.Input["language"],
			"maxFrames":        task.Input["maxFrames"],
			"transcribe":       task.Input["transcribe"],
			"indexToKnowledge": task.Input["indexToKnowledge"],
			"parentDocumentId": task.Input["parentDocumentId"],
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "audio.transcribe" {
		desc.Governed = true
		ap, err := parseAudioTranscribeParams(task.Input, task.Options)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = "audio.transcribe"
			desc.Scope = "workspace:" + ws + ":media:transcribe"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if ap.Provider != "" {
				desc.Destination = "provider:" + ap.Provider + "/" + ap.Model
			} else {
				desc.Destination = "provider:routed"
			}
		}
		previewData = map[string]any{
			"provider":      ap.Provider,
			"model":         ap.Model,
			"file":          ap.File,
			"fileFromTask":  ap.FileFromTask,
			"language":      ap.Language,
			"name":          ap.Name,
			"retentionDays": ap.RetentionDays,
			"prompt":        observer.RedactString(ap.Prompt),
		}
		digestPayload = map[string]any{
			"provider":      ap.Provider,
			"model":         ap.Model,
			"file":          ap.File,
			"fileFromTask":  ap.FileFromTask,
			"language":      ap.Language,
			"name":          ap.Name,
			"retentionDays": ap.RetentionDays,
			"prompt":        ap.Prompt,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "audio.synthesize" {
		desc.Governed = true
		sp, err := parseAudioSynthesizeParams(task.Input, task.Options)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = "audio.synthesize"
			desc.Scope = "workspace:" + ws + ":media:synthesize"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if sp.Provider != "" {
				desc.Destination = "provider:" + sp.Provider + "/" + sp.Model
			} else {
				desc.Destination = "provider:routed"
			}
		}
		previewData = map[string]any{
			"provider":      sp.Provider,
			"model":         sp.Model,
			"voice":         sp.Voice,
			"format":        sp.Format,
			"speed":         sp.Speed,
			"name":          sp.Name,
			"textFromTask":  sp.TextFromTask,
			"retentionDays": sp.RetentionDays,
			"text":          observer.RedactString(sp.Text),
		}
		digestPayload = map[string]any{
			"provider":      sp.Provider,
			"model":         sp.Model,
			"voice":         sp.Voice,
			"format":        sp.Format,
			"speed":         sp.Speed,
			"name":          sp.Name,
			"textFromTask":  sp.TextFromTask,
			"retentionDays": sp.RetentionDays,
			"text":          sp.Text,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Name == "image.generate" {
		desc.Governed = true
		ip, err := parseImageGenerateParams(task.Input, task.Options)
		if err != nil {
			return ActionDescriptor{}, err
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "file"
			desc.Operation = "image.generate"
			desc.Scope = "workspace:" + ws + ":media:generate"
		}
		if task.Options == nil || task.Options.Action == nil || task.Options.Action.Destination == "" {
			if ip.Provider != "" {
				desc.Destination = "provider:" + ip.Provider + "/" + ip.Model
			} else {
				desc.Destination = "provider:routed"
			}
		}
		previewData = map[string]any{
			"provider": ip.Provider,
			"model":    ip.Model,
			"name":     ip.Name,
			"mimeType": ip.MIMEType,
			"size":     ip.Size,
			"prompt":   observer.RedactString(ip.Prompt),
		}
		digestPayload = map[string]any{
			"provider": ip.Provider,
			"model":    ip.Model,
			"name":     ip.Name,
			"mimeType": ip.MIMEType,
			"size":     ip.Size,
			"prompt":   ip.Prompt,
		}
		if iteration != nil {
			digestPayload["iteration_index"] = *iteration
			previewData["iteration_index"] = *iteration
		}
	} else if task.Provider != "" || task.AgentID != "" {
		provider, model := task.Provider, task.Model
		credential := agentCredential(task, nil)
		if task.AgentID != "" && execCtx != nil {
			if selected, ok := execCtx.configuredAgents[task.AgentID]; ok && selected.registry != nil {
				if ag, found := selected.registry.Get(task.AgentID); found {
					provider, model = ag.Provider, ag.Model
					credential = agentCredential(task, ag)
				}
			}
		}
		if task.Options == nil || task.Options.Action == nil {
			desc.Category = "spend"
			desc.Operation = "llm.generate"
			if provider != "" {
				desc.Destination = "provider:" + provider + "/" + model
			} else {
				desc.Destination = "provider:routed"
			}
			if credential != "" {
				desc.Scope = "workspace:" + ws + ":credential:" + credential
			} else if provider != "" {
				desc.Scope = "workspace:" + ws + ":provider:" + provider + ":generate"
			}
		}
		digestPayload["provider"] = provider
		digestPayload["model"] = model
		if task.Options != nil || credential != "" {
			digestPayload["credential"] = credential
		}
		if task.Options != nil {
			if task.Options.Context != nil {
				digestPayload["context"] = task.Options.Context
			}
			if len(task.Options.Images) > 0 {
				digestPayload["imageCount"] = len(task.Options.Images)
				imgDigests := make([]string, len(task.Options.Images))
				for i, img := range task.Options.Images {
					material := img.MIMEType + ":" + img.Base64
					if img.File != nil {
						material = fmt.Sprintf("file:%s:%s@%d:%s", img.File.WorkspaceID, img.File.ID, img.File.Version, img.MIMEType)
					}
					sum := sha256.Sum256([]byte(material))
					imgDigests[i] = hex.EncodeToString(sum[:])
				}
				digestPayload["images"] = imgDigests
			}
		}
		previewData["provider"] = provider
		previewData["model"] = model
		if credential != "" {
			previewData["credentialId"] = credential
		}
		if task.Options != nil && len(task.Options.Images) > 0 {
			previewData["imageCount"] = len(task.Options.Images)
		}
	}

	digest, err := computeParamDigest(desc.Category, desc.Operation, desc.Destination, desc.Scope, digestPayload)
	if err != nil {
		return ActionDescriptor{}, fmt.Errorf("hash action parameters: %w", err)
	}
	desc.ParamDigest = digest
	desc.Preview = encodePreview(previewData)
	iterPart := ""
	if iteration != nil {
		iterPart = fmt.Sprintf("%d", *iteration)
	}
	desc.ActionKey = fmt.Sprintf("act-%x", sha256.Sum256([]byte(rootRunID+"\x00"+task.ID+"\x00"+iterPart+"\x00"+desc.Operation)))
	if explicitKey != "" {
		desc.IdempotencyKey = fmt.Sprintf("act-%x", sha256.Sum256([]byte("explicit\x00"+workflow.ID+"\x00"+task.ID+"\x00"+iterPart+"\x00"+explicitKey)))
	} else if rootRunID != "" {
		desc.IdempotencyKey = fmt.Sprintf("act-%x", sha256.Sum256([]byte("run\x00"+rootRunID+"\x00"+task.ID+"\x00"+iterPart+"\x00"+desc.Operation+"\x00"+desc.ParamDigest)))
	} else {
		desc.IdempotencyKey = "act-" + core.NewID()
	}
	expires := time.Now().UTC().Add(ttl)
	desc.ExpiresAt = &expires
	return desc, nil
}

func computeParamDigest(category, operation, destination, scope string, params any) (string, error) {
	raw, err := json.Marshal(struct {
		Category    string `json:"category"`
		Operation   string `json:"operation"`
		Destination string `json:"destination"`
		Scope       string `json:"scope"`
		Params      any    `json:"params"`
	}{category, operation, destination, scope, params})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func isSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	for _, marker := range []string{
		"secret", "token", "password", "passwd", "api_key", "api-key", "apikey",
		"authorization", "credential", "private_key", "private-key", "code_verifier",
		"cookie", "signature",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func sanitizeMap(input map[string]any, depth int) map[string]any {
	out := make(map[string]any)
	if len(input) == 0 || depth > 4 {
		return out
	}
	keys := slices.Sorted(maps.Keys(input))
	shown := 0
	for _, key := range keys {
		if key == "dep_outputs" {
			continue
		}
		if shown >= maxPreviewKeys {
			out["..."] = fmt.Sprintf("%d more fields", len(keys)-shown)
			break
		}
		out[key] = sanitizeValue(key, input[key], depth+1)
		shown++
	}
	return out
}

func sanitizeValue(key string, value any, depth int) any {
	if isSensitiveKey(key) {
		return "[REDACTED]"
	}
	if strings.EqualFold(key, "base64") {
		if s, ok := value.(string); ok {
			return fmt.Sprintf("[REDACTED: %d chars]", len(s))
		}
		return "[REDACTED]"
	}
	if depth > 4 {
		return "[TRUNCATED]"
	}
	switch v := value.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if strings.HasPrefix(strings.ToLower(trimmed), "bearer ") {
			return "Bearer [REDACTED]"
		}
		if len(v) > maxPreviewString {
			return v[:maxPreviewString] + "..."
		}
		return v
	case map[string]any:
		return sanitizeMap(v, depth)
	case []any:
		limit := min(len(v), 5)
		items := make([]any, 0, limit+1)
		for i := range limit {
			items = append(items, sanitizeValue("", v[i], depth+1))
		}
		if len(v) > limit {
			items = append(items, fmt.Sprintf("... %d more", len(v)-limit))
		}
		return items
	default:
		return v
	}
}

func encodePreview(data map[string]any) string {
	raw, err := json.Marshal(data)
	if err != nil {
		return "{}"
	}
	if len(raw) > maxPreviewBytes {
		return string(raw[:maxPreviewBytes-3]) + "..."
	}
	return string(raw)
}

func validateReason(reason string) (string, error) {
	trimmed := strings.TrimSpace(reason)
	if len(trimmed) > maxReasonLen || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: reason must be at most %d characters without control characters", store.ErrInvalid, maxReasonLen)
	}
	return trimmed, nil
}

func (e *Executor) taskReconciler(task *core.Task) SideEffectReconciler {
	if task.AgentID != "" || task.Provider != "" {
		return nil
	}
	worker, ok := e.registry.Get(task.Name)
	if !ok {
		return nil
	}
	reconciler, _ := worker.(SideEffectReconciler)
	return reconciler
}

func (e *Executor) executeGovernedItem(
	ctx context.Context, execCtx *ExecutionContext, workflow *core.Workflow, task *core.Task,
	handler TaskHandler, inputs map[string]any, iteration *int, preApproved *Approval,
) (map[string]any, error) {
	desc, err := e.describeAction(ctx, execCtx, workflow, task, inputs, iteration)
	if err != nil {
		return nil, err
	}
	var approval *Approval
	if preApproved != nil {
		approval = preApproved
	} else if task.RequiresApproval {
		approved, err := e.waitForApproval(ctx, workflow.ID, task, desc)
		if err != nil {
			return nil, err
		}
		approval = &approved
	}
	if approval != nil {
		if approval.ExpiresAt != nil && !time.Now().Before(*approval.ExpiresAt) {
			e.invalidateOrExpireApproval(ctx, *approval, store.ApprovalExpired, "approval expired before execution")
			return nil, ErrApprovalExpired
		}
		liveDesc, err := e.describeAction(ctx, execCtx, workflow, task, inputs, iteration)
		if err != nil {
			return nil, err
		}
		if approval.ParamDigest != "" && liveDesc.ParamDigest != approval.ParamDigest {
			e.invalidateOrExpireApproval(ctx, *approval, store.ApprovalInvalidated, "action parameters changed after approval")
			return nil, ErrApprovalInvalidated
		}
		desc = liveDesc
	}
	if !desc.Governed || task.RunID == "" {
		return e.executeWithRetry(ctx, execCtx, workflow.ID, task, handler, inputs, iteration)
	}

	approvalID := ""
	if approval != nil {
		approvalID = approval.ID
	}
	if task.Name == "a2a.invoke" || task.Name == "automation.invoke" {
		if err := e.checkOutboundContinuation(ctx, task, desc.IdempotencyKey, iteration); err != nil {
			return nil, err
		}
	}
	effectReq := store.ActionEffect{
		IdempotencyKey: desc.IdempotencyKey,
		RunID:          task.RunID,
		WorkflowID:     workflow.ID,
		TaskID:         task.ID,
		ApprovalID:     approvalID,
		Category:       desc.Category,
		Operation:      desc.Operation,
		Destination:    desc.Destination,
		Scope:          desc.Scope,
		ParamDigest:    desc.ParamDigest,
		RequestedBy:    desc.RequestedBy,
	}
	existing, proceed, err := e.store.BeginActionEffect(ctx, effectReq)
	if errors.Is(err, store.ErrEffectUncertain) {
		reconciler := e.taskReconciler(task)
		if reconciler == nil {
			return nil, fmt.Errorf("%w: %s", store.ErrEffectUncertain, existing.IdempotencyKey)
		}
		applied, extRef, result, recErr := reconciler.Reconcile(ctx, task, inputs, execCtx, existing)
		if recErr != nil {
			return nil, fmt.Errorf("%w: reconciliation failed: %v", store.ErrEffectUncertain, recErr)
		}
		persist, cancel := persistenceContext(ctx)
		if applied {
			_, finErr := e.store.FinishActionEffect(persist, existing.IdempotencyKey, store.EffectSucceeded, extRef, result, "")
			cancel()
			if finErr != nil {
				return nil, finErr
			}
			return result, nil
		}
		_, finErr := e.store.FinishActionEffect(persist, existing.IdempotencyKey, store.EffectFailed, "", nil, "reconciled as not applied")
		cancel()
		if finErr != nil {
			return nil, finErr
		}
		existing, proceed, err = e.store.BeginActionEffect(ctx, effectReq)
	}
	if err != nil {
		return nil, err
	}
	if !proceed {
		if len(existing.Result) == 0 && existing.Status == store.EffectResolved && existing.Resolution == store.ResolutionApplied {
			return map[string]any{"reconciled": true, "resolution": store.ResolutionApplied, "externalRef": existing.ExternalRef}, nil
		}
		return core.DeepCopyMap(existing.Result), nil
	}

	// Execute once under the effect ledger; ambiguous failures stop retries and pause for review.
	execErrCtx := context.WithValue(ctx, governedActionKey{}, existing)
	output, execErr := e.executeWithRetry(execErrCtx, execCtx, workflow.ID, task, handler, inputs, iteration)
	persist, cancel := persistenceContext(ctx)
	defer cancel()
	if execErr == nil {
		extRef := extractExternalRef(output)
		if task.Name == "a2a.invoke" {
			extRef, _ = output["remoteRunId"].(string)
		}
		if _, finErr := e.store.FinishActionEffect(persist, desc.IdempotencyKey, store.EffectSucceeded, extRef, output, ""); finErr != nil {
			return nil, finErr
		}
		return output, nil
	}
	approvalBlocked := errors.Is(execErr, core.ErrToolApprovalBlocked) && !errors.Is(execErr, ErrOutcomeUncertain)
	if errors.Is(execErr, ErrNotApplied) || approvalBlocked {
		_, finErr := e.store.FinishActionEffect(persist, desc.IdempotencyKey, store.EffectFailed, "", nil, execErr.Error())
		return nil, errors.Join(execErr, finErr)
	}
	externalRef := ""
	var receipt *uncertainExternalReceipt
	if errors.As(execErr, &receipt) {
		externalRef = receipt.reference
	}
	updated, finErr := e.store.FinishActionEffect(persist, desc.IdempotencyKey, store.EffectUncertain, externalRef, nil, execErr.Error())
	if finErr == nil {
		ev := events.NewEvent(events.ActionUncertain, updated.WorkflowID, updated.TaskID, map[string]any{
			"workspace_id":   e.store.WorkspaceID(),
			"actor":          updated.RequestedBy,
			"actionKey":      desc.ActionKey,
			"idempotencyKey": updated.IdempotencyKey,
			"category":       updated.Category,
			"operation":      updated.Operation,
			"destination":    updated.Destination,
			"attempt":        task.Attempt,
			"error":          observer.RedactString(updated.Error),
		})
		ev.ID, ev.RunID, ev.Timestamp = core.NewID(), updated.RunID, updated.UpdatedAt
		e.broadcastEvent(ev)
	}
	return nil, errors.Join(fmt.Errorf("%w: %w", store.ErrEffectUncertain, execErr), finErr)
}

// A legacy outbound attempt without a matching receipt cannot be replayed safely.
func (e *Executor) checkOutboundContinuation(ctx context.Context, task *core.Task, key string, iteration *int) error {
	run, err := e.store.GetRunSummary(ctx, task.RunID)
	if err != nil || run.ParentID == "" {
		return err
	}
	if _, err := e.store.GetActionEffect(ctx, key); !errors.Is(err, store.ErrNotFound) {
		return err
	}
	seen := make(map[string]bool)
	for id := run.ParentID; id != ""; {
		if seen[id] {
			return fmt.Errorf("%w: invalid outbound execution lineage", ErrOutcomeUncertain)
		}
		seen[id] = true
		prior, err := e.store.GetRun(ctx, id)
		if err != nil {
			return err
		}
		for _, record := range prior.Tasks {
			if record.ID == task.ID && record.Attempt > 0 &&
				(iteration == nil || record.Iteration == nil || *record.Iteration >= *iteration) {
				return fmt.Errorf("%w: previous %s attempt has no matching receipt", ErrOutcomeUncertain, task.Name)
			}
		}
		id = prior.ParentID
	}
	return nil
}

type governedActionKey struct{}

func extractExternalRef(output map[string]any) string {
	if ref, ok := output["externalRef"].(string); ok && len(ref) <= 256 {
		return ref
	}
	if raw, ok := output["file"].(core.FileHandle); ok && raw.ID != "" {
		return fmt.Sprintf("%s@v%d", raw.ID, raw.Version)
	}
	if raw, ok := output["file"].(map[string]any); ok {
		if id, ok := raw["id"].(string); ok && id != "" {
			return fmt.Sprintf("%s@v%v", id, raw["version"])
		}
	}
	return ""
}
