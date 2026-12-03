package omaruntime

// Attachments move through the bridge in both directions, because the
// sandbox holds no Multica credential and OMA's Files API is reachable only
// from the bridge.
//
// Into the sandbox, when a task is claimed: the issue's attachments, and the
// triggering comment's, are read with the task's own credential, uploaded to
// OMA Files and planned as `file` session resources under /data/attachments
// (SessionPlan.Attachments). Whatever cannot be carried is named in the prompt
// as unavailable. On a continued session, the attachments it does not hold yet
// are added to it before the follow-up is sent.
//
// Out of the sandbox, when a turn has ended: the agent recorded which file of
// /mnt/session/outputs goes where (task_upload_intent, written by the Multica
// MCP tools). The bridge reads those intents, fetches each file from the
// session's collected outputs, uploads it to Multica with the task's
// credential and settles the intent. Files nobody recorded are not uploaded.
// Intents that end without an upload say why in the reply.
//
// Data shapes:
//
//	multicaAttachment  one attachment as Multica lists it
//	inboundResult      what a run is given: UploadedFile (mounted) + unavailable names
//	sessionResource    one resource a session already holds
//	UploadIntent       one recorded upload, as the server stores and settles it
//	OutputFile         one file of the session's collected outputs
//	taskFiles          what the bridge keeps for a task between steps (never persisted)

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	// maxInboundFileBytes is OMA Files' default upload limit (UPLOAD_MAX_BYTES).
	maxInboundFileBytes = 25 << 20
	// maxInboundTotalBytes and maxInboundFiles bound what one task carries in;
	// the transfers share the bridge step's 30 seconds.
	maxInboundTotalBytes = 100 << 20
	maxInboundFiles      = 20
	// maxOutboundFileBytes is what one recorded upload may carry out, for the
	// same reason.
	maxOutboundFileBytes = 25 << 20
	// maxFilenameBytes keeps a mount path's file name short.
	maxFilenameBytes = 200
	// omaFileSep joins a Multica attachment's ID and its name in the OMA file's
	// name, so a later run finds the file it already uploaded.
	omaFileSep = "__"
	// outputsDir is where the agent writes what it wants out of the sandbox.
	outputsDir = "/mnt/session/outputs/"
	// maxIntentAttempts bounds retries of one recorded upload that keeps
	// failing; it is then settled as skipped with the reason in the reply.
	maxIntentAttempts = 5
)

// outputsGrace is how long a recorded file may be missing from the session's
// outputs after the turn ended, because OMA collects them as the turn
// finalizes.
var outputsGrace = 10 * time.Second

// multicaAttachment is the part of Multica's attachment response the bridge
// reads (the issue's `attachments`, GET /api/attachments/{id}).
type multicaAttachment struct {
	ID          string  `json:"id"`
	Filename    string  `json:"filename"`
	ContentType string  `json:"content_type"`
	SizeBytes   int64   `json:"size_bytes"`
	DownloadURL string  `json:"download_url"`
	CommentID   *string `json:"comment_id"`
}

// inboundResult is what a run is given. Files are mounted; Unavailable names
// the attachments that are not, each with the reason.
type inboundResult struct {
	Files       []UploadedFile
	Unavailable []string
}

// sessionResource is one resource a session holds (GET /sessions/{id}/resources).
type sessionResource struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	FileID    string `json:"file_id"`
	MountPath string `json:"mount_path"`
}

// UploadIntent is a file the agent asked to have uploaded, as the server lists
// it (GET /api/daemon/tasks/{id}/upload-intents). It is settled once.
type UploadIntent struct {
	ID         string  `json:"id"`
	Path       string  `json:"path"`
	TargetType string  `json:"target_type"`
	TargetID   *string `json:"target_id"`
	SettledAt  *string `json:"settled_at"`
	Outcome    *string `json:"outcome"`
	ResultID   *string `json:"result_id"`
	Note       *string `json:"note"`
}

// Intent outcomes, as the server stores them.
const (
	outcomeUploaded = "uploaded"
	outcomeSkipped  = "skipped"
)

// OutputFile is one file of a session's collected outputs
// (GET /v1/sessions/{id}/outputs, an OMA extension). Outputs are flat: a file
// in a subdirectory is not listed and cannot be read back.
type OutputFile struct {
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"size_bytes"`
	MediaType string `json:"media_type"`
}

// taskFiles is what the bridge keeps for a task between steps. It is held in
// memory only: the task credential is never persisted, so after a restart the
// bridge can no longer upload for the task and says so in the reply.
type taskFiles struct {
	ticket string
	// uploaded maps an intent to the result of its upload, kept until the
	// intent is settled, so a failed settle never repeats an upload.
	uploaded map[string]string
	// attempts counts failed transfers per intent.
	attempts map[string]int
	// missingSince is when an intent's file was first not found in the outputs.
	missingSince map[string]time.Time
}

func (b *Bridge) holdTaskFiles(t *ClaimedTask) {
	if t.AuthTicket == "" {
		return
	}
	b.files[t.ID] = &taskFiles{ticket: t.AuthTicket, uploaded: map[string]string{}, attempts: map[string]int{}, missingSince: map[string]time.Time{}}
}

// ---- HTTP -----------------------------------------------------------------

// upload posts one file as multipart/form-data under the "file" field, with
// extra form fields, and decodes the JSON answer into out.
func (c *Client) upload(ctx context.Context, apiPath, filename string, data []byte, fields map[string]string, out any) error {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	// The part carries the file's media type; OMA keeps it as the file's.
	contentType := mime.TypeByExtension(path.Ext(filename))
	if contentType == "" {
		contentType = http.DetectContentType(data)
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, quoteEscaper.Replace(filename)))
	header.Set("Content-Type", contentType)
	part, err := w.CreatePart(header)
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	for k, v := range fields {
		if err := w.WriteField(k, v); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.send(ctx, http.MethodPost, apiPath, w.FormDataContentType(), &body, out)
}

var errFileTooLarge = errors.New("file too large")

// download fetches at most limit bytes. A site-relative URL is served by this
// API and carries its credential; an absolute URL is presigned and does not.
// Redirects are followed (Go drops the credential on a cross-host hop), as
// attachment downloads redirect to the storage provider.
func (c *Client) download(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	relative := strings.HasPrefix(rawURL, "/") && !strings.HasPrefix(rawURL, "//")
	target := rawURL
	if relative {
		target = c.base + rawURL
	} else if u, err := url.Parse(rawURL); err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && !(u.Scheme == "http" && strings.HasPrefix(c.base, "http://"))) {
		return nil, fmt.Errorf("invalid download URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid download URL")
	}
	if relative {
		req.Header.Set("Authorization", "Bearer "+c.ticket)
		if c.workspaceID != "" {
			req.Header.Set("X-Workspace-ID", c.workspaceID)
		}
	}
	client := &http.Client{Timeout: 2 * time.Minute, Transport: c.http.Transport}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s download transport failed", c.service)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &APIError{Service: c.service, Status: resp.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s download failed", c.service)
	}
	if int64(len(b)) > limit {
		return nil, errFileTooLarge
	}
	return b, nil
}

// send is call for a prepared body, such as a multipart form.
func (c *Client) send(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("build %s request: %w", c.service, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.ticket)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	if c.workspaceID != "" {
		req.Header.Set("X-Workspace-ID", c.workspaceID)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s API transport failed", c.service)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{Service: c.service, Status: resp.StatusCode, RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read %s response failed", c.service)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("invalid %s JSON response", c.service)
		}
	}
	return nil
}

func (c *Client) sessionResources(ctx context.Context, sessionID string) ([]sessionResource, error) {
	q := url.Values{"limit": {"100"}}
	var all []sessionResource
	for range 10 {
		var page struct {
			Data     []sessionResource `json:"data"`
			NextPage *string           `json:"next_page"`
		}
		if err := c.call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/resources?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if page.NextPage == nil || *page.NextPage == "" || *page.NextPage == q.Get("page") {
			break
		}
		q.Set("page", *page.NextPage)
	}
	return all, nil
}

// ---- Into the sandbox -------------------------------------------------------

// selectInbound is what a task is given from the issue's attachments: the
// issue's own, and the triggering comment's. Other comments' attachments stay
// where they are; the agent can read one with attachment_download.
func selectInbound(list []multicaAttachment, triggerCommentID string) []multicaAttachment {
	var wanted []multicaAttachment
	for _, a := range list {
		if a.CommentID == nil || *a.CommentID == "" || (triggerCommentID != "" && *a.CommentID == triggerCommentID) {
			wanted = append(wanted, a)
		}
	}
	return wanted
}

// attachmentName is a path-free, bounded file name for a mount path.
func attachmentName(filename string) string {
	name := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 0x20 {
			return '_'
		}
		return r
	}, strings.TrimSpace(filename))
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	if len(name) > maxFilenameBytes {
		name = strings.ToValidUTF8(name[len(name)-maxFilenameBytes:], "")
	}
	return name
}

// priorMounts reads what an earlier session holds under /data/attachments: the
// mount paths in use, and for each Multica attachment it carries the file and
// path it was mounted with. A session that cannot be read counts as holding
// nothing, so its attachments are uploaded again.
func priorMounts(ctx context.Context, oma *Client, sessionID string) (used map[string]bool, mounted map[string]FileResource) {
	used, mounted = map[string]bool{}, map[string]FileResource{}
	if sessionID == "" {
		return
	}
	resources, err := oma.sessionResources(ctx, sessionID)
	if err != nil {
		return
	}
	for _, res := range resources {
		rest, ok := strings.CutPrefix(res.MountPath, AttachmentsDir+"/")
		if res.Type != "file" || !ok || res.FileID == "" {
			continue
		}
		used[rest] = true
		var file struct {
			Filename string `json:"filename"`
		}
		if err := oma.call(ctx, http.MethodGet, "/files/"+url.PathEscape(res.FileID), nil, &file); err != nil {
			continue
		}
		if id, _, ok := strings.Cut(file.Filename, omaFileSep); ok && id != "" {
			mounted[id] = FileResource{FileID: res.FileID, MountPath: res.MountPath}
		}
	}
	return
}

// inbound carries a task's attachments into OMA Files. It never fails the
// task: an attachment that cannot be carried is listed as unavailable, so the
// agent knows it exists. Only the end of ctx stops it. A file an earlier
// session of the issue already holds is mounted again, not uploaded again.
func (b *Bridge) inbound(ctx context.Context, asTask *Client, t *ClaimedTask, list []multicaAttachment) (inboundResult, error) {
	wanted := selectInbound(list, t.TriggerCommentID)
	var res inboundResult
	if len(wanted) == 0 {
		return res, nil
	}
	oma := b.sessions.Client()
	used, mounted := priorMounts(ctx, oma, t.PriorSessionID)
	var total int64
	for _, a := range wanted {
		name := attachmentName(a.Filename)
		skip := func(reason string) { res.Unavailable = append(res.Unavailable, fmt.Sprintf("%s (%s)", name, reason)) }
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if m, ok := mounted[a.ID]; ok {
			res.Files = append(res.Files, UploadedFile{FileID: m.FileID, Filename: name, MountPath: m.MountPath})
			continue
		}
		if len(res.Files) >= maxInboundFiles {
			skip(fmt.Sprintf("more than %d attachments", maxInboundFiles))
			continue
		}
		// The download link of the list may be a minute old; ask for a fresh one.
		var current multicaAttachment
		if err := asTask.call(ctx, http.MethodGet, "/api/attachments/"+url.PathEscape(a.ID), nil, &current); err != nil {
			if notFound(err) {
				skip("deleted")
			} else if ctx.Err() == nil {
				skip("could not be read")
			}
			continue
		}
		if current.SizeBytes > maxInboundFileBytes {
			skip(fmt.Sprintf("too large: %s, limit %s", megabytes(current.SizeBytes), megabytes(maxInboundFileBytes)))
			continue
		}
		if total+current.SizeBytes > maxInboundTotalBytes {
			skip(fmt.Sprintf("over the %s limit for one task", megabytes(maxInboundTotalBytes)))
			continue
		}
		data, err := asTask.download(ctx, current.DownloadURL, maxInboundFileBytes)
		if errors.Is(err, errFileTooLarge) {
			skip(fmt.Sprintf("too large, limit %s", megabytes(maxInboundFileBytes)))
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				skip("could not be downloaded")
			}
			continue
		}
		var file struct {
			ID string `json:"id"`
		}
		err = oma.upload(ctx, "/files", a.ID+omaFileSep+name, data, nil, &file)
		switch {
		case ctx.Err() != nil:
			return res, ctx.Err()
		case definitelyRejected(err):
			skip("rejected by OMA Files")
			continue
		case err != nil || file.ID == "":
			skip("could not be uploaded to OMA")
			continue
		}
		total += int64(len(data))
		res.Files = append(res.Files, UploadedFile{FileID: file.ID, Filename: name, MountPath: mountPath(name, used)})
	}
	return res, nil
}

func megabytes(n int64) string { return fmt.Sprintf("%.1f MB", float64(n)/(1<<20)) }

// attachToSession adds the planned attachments a continued session does not
// hold. A file already mounted is left alone, so repeating this after a crash
// adds nothing; a path held by another file is refused by OMA, which the
// caller treats as a session that cannot take the follow-up.
func (s *Sessions) attachToSession(ctx context.Context, sessionID string, files []FileResource) error {
	if len(files) == 0 {
		return nil
	}
	held, err := s.client.sessionResources(ctx, sessionID)
	if err != nil {
		return err
	}
	mounted := map[string]bool{}
	for _, res := range held {
		if res.Type == "file" {
			mounted[res.FileID+"\x00"+res.MountPath] = true
		}
	}
	for _, f := range files {
		if mounted[f.FileID+"\x00"+f.MountPath] {
			continue
		}
		body := map[string]string{"type": "file", "file_id": f.FileID, "mount_path": f.MountPath}
		if err := s.client.call(ctx, http.MethodPost, "/sessions/"+url.PathEscape(sessionID)+"/resources", body, nil); err != nil {
			return err
		}
	}
	return nil
}

// ---- Out of the sandbox -----------------------------------------------------

// sendFiles uploads what the agent recorded, once its turn has ended. It is
// called again until it reports done, and repeating a step is harmless: a
// settled intent is skipped, an upload made but not yet settled is settled
// from memory, never uploaded twice. It returns the notice for the reply: the
// intents that did not end in an upload, each with its reason.
func (b *Bridge) sendFiles(ctx context.Context, r *Run) (notes string, done bool, err error) {
	var intents []UploadIntent
	if err := b.multica.call(ctx, http.MethodGet, "/api/daemon/tasks/"+url.PathEscape(r.TaskID)+"/upload-intents", nil, &intents); err != nil {
		if notFound(err) {
			return "", true, nil
		}
		return "", false, fmt.Errorf("read upload intents: %w", err)
	}
	var outputs []OutputFile
	haveOutputs := false
	for i := range intents {
		in := &intents[i]
		if in.SettledAt != nil {
			continue
		}
		if !haveOutputs {
			if outputs, err = b.sessionOutputs(ctx, r.SessionID); err != nil {
				return "", false, err
			}
			haveOutputs = true
		}
		s, wait, err := b.sendIntent(ctx, r, in, outputs)
		if err != nil {
			return "", false, err
		}
		if wait {
			return "", false, nil
		}
		if err := b.settle(ctx, r.TaskID, in, s); err != nil {
			return "", false, err
		}
	}
	return intentNotes(intents), true, nil
}

// settlement is how one intent ends.
type settlement struct{ Outcome, ResultID, Note string }

func skipped(format string, args ...any) settlement {
	return settlement{Outcome: outcomeSkipped, Note: fmt.Sprintf(format, args...)}
}

// settle records an intent's end on the server and in the list being worked.
func (b *Bridge) settle(ctx context.Context, taskID string, in *UploadIntent, s settlement) error {
	body := map[string]string{"outcome": s.Outcome}
	if s.ResultID != "" {
		body["result_id"] = s.ResultID
	}
	if s.Note != "" {
		body["note"] = s.Note
	}
	if err := b.multica.call(ctx, http.MethodPost, "/api/daemon/tasks/"+url.PathEscape(taskID)+"/upload-intents/"+url.PathEscape(in.ID)+"/settle", body, nil); err != nil {
		return fmt.Errorf("settle upload intent: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	in.SettledAt, in.Outcome = &now, &s.Outcome
	if s.Note != "" {
		in.Note = &s.Note
	}
	if tf := b.files[taskID]; tf != nil {
		delete(tf.uploaded, in.ID)
		delete(tf.attempts, in.ID)
		delete(tf.missingSince, in.ID)
	}
	return nil
}

// sendIntent moves one recorded file. A permanent problem is a skipped
// settlement. A transient one is an error, retried on the next step until
// maxIntentAttempts. wait reports a file not in the outputs yet.
func (b *Bridge) sendIntent(ctx context.Context, r *Run, in *UploadIntent, outputs []OutputFile) (s settlement, wait bool, err error) {
	tf := b.files[r.TaskID]
	if tf == nil {
		return skipped("not uploaded, or the upload could not be confirmed: the bridge restarted while this turn was ending"), false, nil
	}
	if id, ok := tf.uploaded[in.ID]; ok {
		return settlement{Outcome: outcomeUploaded, ResultID: id}, false, nil
	}
	name, ok := strings.CutPrefix(in.Path, outputsDir)
	if !ok || name == "" || strings.Contains(name, "/") {
		return skipped("only files directly in %s are collected", strings.TrimSuffix(outputsDir, "/")), false, nil
	}
	if strings.EqualFold(in.TargetType, "skill") {
		if ext := strings.ToLower(pathExt(name)); ext != ".zip" && ext != ".skill" {
			return skipped("a skill is imported from a .skill or .zip archive; write one directly in /mnt/session/outputs, packing a directory first"), false, nil
		}
	}
	var file *OutputFile
	for i := range outputs {
		if outputs[i].Filename == name {
			file = &outputs[i]
		}
	}
	if file == nil {
		first, seen := tf.missingSince[in.ID]
		if !seen {
			tf.missingSince[in.ID] = time.Now()
			first = time.Now()
		}
		if time.Since(first) < outputsGrace {
			return settlement{}, true, nil
		}
		return skipped("no such file in %s when the turn ended", strings.TrimSuffix(outputsDir, "/")), false, nil
	}
	if file.SizeBytes > maxOutboundFileBytes {
		return skipped("too large: %s, limit %s", megabytes(file.SizeBytes), megabytes(maxOutboundFileBytes)), false, nil
	}
	fail := func(err error) (settlement, bool, error) {
		if ctx.Err() != nil {
			return settlement{}, false, ctx.Err()
		}
		var ae *APIError
		if errors.As(err, &ae) && definitelyRejected(err) {
			return skipped("%s refused the transfer (HTTP %d)", ae.Service, ae.Status), false, nil
		}
		tf.attempts[in.ID]++
		if tf.attempts[in.ID] >= maxIntentAttempts {
			return skipped("the transfer failed %d times", maxIntentAttempts), false, nil
		}
		return settlement{}, false, fmt.Errorf("transfer %s: %w", name, err)
	}
	data, err := b.sessions.Client().download(ctx, "/sessions/"+url.PathEscape(r.SessionID)+"/outputs/"+url.PathEscape(name), maxOutboundFileBytes)
	if errors.Is(err, errFileTooLarge) {
		return skipped("too large, limit %s", megabytes(maxOutboundFileBytes)), false, nil
	}
	if err != nil {
		if notFound(err) {
			return skipped("no such file in %s when the turn ended", strings.TrimSuffix(outputsDir, "/")), false, nil
		}
		return fail(err)
	}
	asTask := newClient("Multica", b.multica.base, tf.ticket, b.cfg.WorkspaceID)
	var id string
	switch in.TargetType {
	case "issue", "comment":
		if in.TargetID == nil {
			return skipped("the intent has no target"), false, nil
		}
		var att struct {
			ID string `json:"id"`
		}
		err = asTask.upload(ctx, "/api/upload-file", name, data, map[string]string{in.TargetType + "_id": *in.TargetID}, &att)
		id = att.ID
	case "chat_reply":
		var att struct {
			ID string `json:"id"`
		}
		err = asTask.upload(ctx, "/api/upload-file", name, data, map[string]string{"task_id": r.TaskID}, &att)
		id = att.ID
	case "skill":
		var imported struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
			ID     string `json:"id"`
			Skill  *struct {
				ID string `json:"id"`
			} `json:"skill"`
		}
		err = asTask.upload(ctx, "/api/skills/import", name, data, nil, &imported)
		if err == nil {
			switch {
			case imported.Skill != nil && imported.Skill.ID != "" && (imported.Status == "created" || imported.Status == "updated"):
				id = imported.Skill.ID
			case imported.Status == "" && imported.ID != "":
				id = imported.ID
			default:
				return skipped("the skill was not imported (%s)", firstNonEmpty(imported.Status, "no result")), false, nil
			}
		}
	default:
		return skipped("unknown upload target %q", in.TargetType), false, nil
	}
	if err != nil {
		return fail(err)
	}
	if strings.TrimSpace(id) == "" {
		return skipped("Multica did not return the new attachment"), false, nil
	}
	tf.uploaded[in.ID] = id
	return settlement{Outcome: outcomeUploaded, ResultID: id}, false, nil
}

func pathExt(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i:]
	}
	return ""
}

// sessionOutputs lists the session's collected outputs. A session without any
// (or OMA without the extension) has none.
func (b *Bridge) sessionOutputs(ctx context.Context, sessionID string) ([]OutputFile, error) {
	if sessionID == "" {
		return nil, nil
	}
	var page struct {
		Data []OutputFile `json:"data"`
	}
	if err := b.sessions.Client().call(ctx, http.MethodGet, "/sessions/"+url.PathEscape(sessionID)+"/outputs", nil, &page); err != nil {
		if notFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("list session outputs: %w", err)
	}
	return page.Data, nil
}

// intentNotes is the reply's notice about files that did not reach Multica.
func intentNotes(intents []UploadIntent) string {
	var out strings.Builder
	for _, in := range intents {
		if in.Outcome == nil || *in.Outcome != outcomeSkipped {
			continue
		}
		note := ""
		if in.Note != nil {
			note = *in.Note
		}
		fmt.Fprintf(&out, "- %s: %s\n", strconv.Quote(in.Path), note)
	}
	if out.Len() == 0 {
		return ""
	}
	return "Files that were not uploaded:\n" + strings.TrimSuffix(out.String(), "\n")
}

// withNotes adds the notice to the agent's final message.
func withNotes(output, notes string) string {
	if notes == "" {
		return output
	}
	if output == "" {
		return notes
	}
	return output + "\n\n" + notes
}

// quoteEscaper escapes a file name for a multipart Content-Disposition.
var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")
