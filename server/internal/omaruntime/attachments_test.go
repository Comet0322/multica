package omaruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// attMultica serves the Multica endpoints attachments use, in front of the
// fake daemon API: the issue with its attachments, attachment metadata and
// downloads, uploads, skill import, and the upload intents with their
// settlement. Every request's credential is kept, so a test can see which one
// carried what.
type attMultica struct {
	t     *testing.T
	inner http.Handler
	mu    sync.Mutex

	list    []multicaAttachment
	meta    map[string]multicaAttachment // by ID; absent means deleted
	content map[string][]byte
	intents []*UploadIntent

	uploads      []attUpload
	skillImports []attUpload
	downloadAuth []string
	uploadStatus int // forced answer for upload-file; 0 serves it
	settleFails  int // settles answered 500 before they succeed
	settleCalls  int
	nextID       int
	// The first slowDownloads downloads take downloadDelay to answer.
	slowDownloads int
	downloadDelay time.Duration
}

type attUpload struct {
	Auth, Filename string
	Fields         map[string]string
	Data           []byte
}

func newAttMultica(t *testing.T, inner http.Handler) (*attMultica, *httptest.Server) {
	f := &attMultica{t: t, inner: inner, meta: map[string]multicaAttachment{}, content: map[string][]byte{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, s
}

// attach makes an attachment of the issue (comment == "") or of a comment.
func (f *attMultica) attach(id, filename, comment string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := multicaAttachment{ID: id, Filename: filename, SizeBytes: int64(len(data))}
	if comment != "" {
		a.CommentID = &comment
	}
	f.list = append(f.list, a)
	a.DownloadURL = "/dl/" + id
	f.meta[id] = a
	f.content[id] = data
}

func (f *attMultica) intent(id, path, target, targetID string) *UploadIntent {
	f.mu.Lock()
	defer f.mu.Unlock()
	in := &UploadIntent{ID: id, Path: path, TargetType: target}
	if targetID != "" {
		in.TargetID = &targetID
	}
	f.intents = append(f.intents, in)
	return in
}

func (f *attMultica) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	auth := r.Header.Get("Authorization")
	switch {
	case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "issues":
		json.NewEncoder(w).Encode(map[string]any{"title": "Fix the build", "description": "It is red.", "attachments": f.list})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "attachments":
		a, ok := f.meta[parts[2]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(a)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "dl":
		f.downloadAuth = append(f.downloadAuth, auth)
		var delay time.Duration
		if f.slowDownloads > 0 {
			f.slowDownloads--
			delay = f.downloadDelay
		}
		data := f.content[parts[1]]
		f.mu.Unlock()
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
		}
		f.mu.Lock()
		w.Write(data)
	case r.Method == http.MethodPost && r.URL.Path == "/api/upload-file":
		up := f.readUpload(r)
		if f.uploadStatus != 0 {
			w.WriteHeader(f.uploadStatus)
			return
		}
		f.uploads = append(f.uploads, up)
		f.nextID++
		json.NewEncoder(w).Encode(map[string]string{"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextID)})
	case r.Method == http.MethodPost && r.URL.Path == "/api/skills/import":
		f.skillImports = append(f.skillImports, f.readUpload(r))
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"status": "created", "skill": map[string]string{"id": "11111111-1111-4111-8111-111111111111"}})
	case len(parts) == 5 && parts[2] == "tasks" && parts[4] == "upload-intents" && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(append([]*UploadIntent{}, f.intents...))
	case len(parts) == 7 && parts[4] == "upload-intents" && parts[6] == "settle":
		f.settleCalls++
		if f.settleFails > 0 {
			f.settleFails--
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var body settlement2
		json.NewDecoder(r.Body).Decode(&body)
		for _, in := range f.intents {
			if in.ID == parts[5] && in.SettledAt == nil {
				now := "2026-01-01T00:00:00Z"
				in.SettledAt, in.Outcome = &now, &body.Outcome
				if body.ResultID != "" {
					in.ResultID = &body.ResultID
				}
				if body.Note != "" {
					in.Note = &body.Note
				}
			}
		}
		w.Write([]byte(`{}`))
	default:
		f.mu.Unlock()
		f.inner.ServeHTTP(w, r)
		f.mu.Lock()
	}
}

type settlement2 struct {
	Outcome  string `json:"outcome"`
	ResultID string `json:"result_id"`
	Note     string `json:"note"`
}

func (f *attMultica) readUpload(r *http.Request) attUpload {
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		f.t.Errorf("upload is not multipart: %v", err)
	}
	up := attUpload{Auth: r.Header.Get("Authorization"), Fields: map[string]string{}}
	for k, v := range r.MultipartForm.Value {
		up.Fields[k] = v[0]
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		f.t.Errorf("upload has no file: %v", err)
		return up
	}
	up.Filename = header.Filename
	up.Data, _ = io.ReadAll(file)
	return up
}

func (f *attMultica) outcomes() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for _, in := range f.intents {
		if in.Outcome != nil {
			out[in.ID] = *in.Outcome
		}
	}
	return out
}

func (f *attMultica) uploadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads)
}

// attOMA serves OMA Files, session resources and session outputs, in front of
// the fake sessions API.
type attOMA struct {
	t     *testing.T
	inner http.Handler
	mu    sync.Mutex

	files       map[string]attFile
	fileUploads []string // filenames, in order
	reject      map[string]int
	added       map[string][]sessionResource // POSTed to a session
	outputs     map[string][]OutputFile
	outputData  map[string][]byte
	outputReads []string
	nextFile    int
}

type attFile struct {
	Filename string
	Data     []byte
}

func newAttOMA(t *testing.T, inner http.Handler) (*attOMA, *httptest.Server) {
	f := &attOMA{t: t, inner: inner, files: map[string]attFile{}, reject: map[string]int{}, added: map[string][]sessionResource{}, outputs: map[string][]OutputFile{}, outputData: map[string][]byte{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	return f, s
}

func (f *attOMA) output(session, name string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outputs[session] = append(f.outputs[session], OutputFile{Filename: name, SizeBytes: int64(len(data)), MediaType: "text/plain"})
	f.outputData[session+"/"+name] = data
}

func (f *attOMA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/files":
		r.ParseMultipartForm(64 << 20)
		file, header, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, _ := io.ReadAll(file)
		for part, status := range f.reject {
			if strings.HasSuffix(header.Filename, part) {
				w.WriteHeader(status)
				return
			}
		}
		f.nextFile++
		id := fmt.Sprintf("file_%d", f.nextFile)
		f.files[id] = attFile{header.Filename, data}
		f.fileUploads = append(f.fileUploads, header.Filename)
		json.NewEncoder(w).Encode(map[string]any{"id": id, "filename": header.Filename, "size_bytes": len(data), "type": "file"})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "files":
		file, ok := f.files[parts[1]]
		if !ok {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": parts[1], "filename": file.Filename, "size_bytes": len(file.Data)})
	case len(parts) == 3 && parts[0] == "sessions" && parts[2] == "resources":
		session := parts[1]
		if r.Method == http.MethodPost {
			var res sessionResource
			json.NewDecoder(r.Body).Decode(&res)
			f.added[session] = append(f.added[session], res)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{}`))
			return
		}
		held := append([]sessionResource{}, f.added[session]...)
		if c, ok := f.inner.(interface {
			createdResources(string) []sessionResource
		}); ok {
			held = append(c.createdResources(session), held...)
		}
		json.NewEncoder(w).Encode(map[string]any{"data": held, "next_page": nil})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "sessions" && parts[2] == "outputs":
		json.NewEncoder(w).Encode(map[string]any{"data": append([]OutputFile{}, f.outputs[parts[1]]...), "has_more": false})
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "sessions" && parts[2] == "outputs":
		name := strings.ReplaceAll(parts[3], "%20", " ")
		f.outputReads = append(f.outputReads, name)
		data, ok := f.outputData[parts[1]+"/"+name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	default:
		if f.inner == nil {
			http.NotFound(w, r)
			return
		}
		f.mu.Unlock()
		f.inner.ServeHTTP(w, r)
		f.mu.Lock()
	}
}

// loopOMA is the fake sessions API with the environment lookup a bridge
// makes, and a view of what each created session was given as resources.
type loopOMA struct{ *fakeOMA }

func (l loopOMA) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/environments/"+testEnv {
		json.NewEncoder(w).Encode(map[string]string{"id": testEnv})
		return
	}
	l.fakeOMA.ServeHTTP(w, r)
}

func (l loopOMA) createdResources(session string) []sessionResource {
	l.fakeOMA.mu.Lock()
	defer l.fakeOMA.mu.Unlock()
	var n int
	if _, err := fmt.Sscanf(session, "sess_%d", &n); err != nil || n < 1 || n > len(l.fakeOMA.creates) {
		return nil
	}
	var out []sessionResource
	for _, raw := range l.fakeOMA.creates[n-1]["resources"].([]any) {
		m := raw.(map[string]any)
		out = append(out, sessionResource{Type: "file", FileID: m["file_id"].(string), MountPath: m["mount_path"].(string)})
	}
	return out
}

// attRig is a bridge's world: fake Multica and OMA with files, the fake
// daemon API behind the first and the fake sessions API behind the second.
type attRig struct {
	t                  *testing.T
	multica            *attMultica
	daemon             *fakeMultica
	oma                *attOMA
	sessions           *fakeOMA
	omaURL, multicaURL string
}

func newAttRig(t *testing.T) *attRig {
	t.Helper()
	sessions, _ := newFakeOMA(t)
	daemon, _ := newFakeMultica(t)
	daemon.issueKey = ""
	om, omSrv := newAttOMA(t, loopOMA{sessions})
	mu, muSrv := newAttMultica(t, daemon)
	return &attRig{t: t, multica: mu, daemon: daemon, oma: om, sessions: sessions, omaURL: omSrv.URL, multicaURL: muSrv.URL}
}

func (g *attRig) start(journal *memJournal, mutate ...func(*BridgeConfig)) {
	startBridge(g.t, g.multicaURL, g.omaURL, journal, mutate...)
}

func (g *attRig) createdPrompt(index int) string {
	g.sessions.mu.Lock()
	defer g.sessions.mu.Unlock()
	return g.sessions.creates[index]["initial_events"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
}

func (g *attRig) createdResources(index int) []map[string]any {
	g.sessions.mu.Lock()
	defer g.sessions.mu.Unlock()
	var out []map[string]any
	for _, r := range g.sessions.creates[index]["resources"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func finishTurn(g *attRig, session, text string) {
	g.sessions.message(session, "evt_m_"+session, "2026-01-01T00:00:01Z", text)
	g.sessions.idle(session, "evt_i_"+session, "2026-01-01T00:00:02Z", "end_turn")
}

func TestIssueAndTriggerCommentAttachmentsAreMountedAndTheRestListedAsUnavailable(t *testing.T) {
	g := newAttRig(t)
	g.multica.attach("a1", "shot.png", "", []byte("png-bytes"))
	g.multica.attach("a2", "elsewhere.txt", "c-other", []byte("another comment's"))
	g.multica.attach("a3", "trigger.txt", "c-trigger", []byte("triggering comment's"))
	g.multica.attach("a4", "huge.bin", "", []byte("x"))
	g.multica.meta["a4"] = func() multicaAttachment { m := g.multica.meta["a4"]; m.SizeBytes = 30 << 20; return m }()
	g.multica.attach("a5", "gone.txt", "", []byte("x"))
	delete(g.multica.meta, "a5")
	g.multica.attach("a6", "bad.exe", "", []byte("MZ"))
	g.oma.reject[".exe"] = http.StatusUnsupportedMediaType
	task := bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`)
	task.TriggerCommentID = "c-trigger"
	g.daemon.enqueue(task)
	g.start(&memJournal{})
	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })

	g.oma.mu.Lock()
	uploaded := append([]string{}, g.oma.fileUploads...)
	g.oma.mu.Unlock()
	if strings.Join(uploaded, ",") != "a1__shot.png,a3__trigger.txt" {
		t.Fatalf("files uploaded to OMA = %v; want the issue's and the triggering comment's, named with their attachment IDs", uploaded)
	}
	resources := g.createdResources(0)
	if len(resources) != 2 || resources[0]["mount_path"] != "/data/attachments/shot.png" || resources[1]["mount_path"] != "/data/attachments/trigger.txt" || resources[0]["type"] != "file" || resources[0]["file_id"] != "file_1" {
		t.Fatalf("session resources = %v", resources)
	}
	prompt := g.createdPrompt(0)
	for _, want := range []string{"- /data/attachments/shot.png\n", "- /data/attachments/trigger.txt\n", "huge.bin (too large: 30.0 MB, limit 25.0 MB): not available", "gone.txt (deleted): not available", "bad.exe (rejected by OMA Files): not available"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "elsewhere.txt") {
		t.Error("another comment's attachment is in the prompt")
	}
	g.multica.mu.Lock()
	defer g.multica.mu.Unlock()
	for _, auth := range g.multica.downloadAuth {
		if auth != "Bearer mat_task_task-1" {
			t.Errorf("a download used %q; attachments are read with the task's own credential", auth)
		}
	}
}

func TestAttachmentsWithTheSameNameGetDistinctMountPaths(t *testing.T) {
	g := newAttRig(t)
	g.multica.attach("a1", "image.png", "", []byte("one"))
	g.multica.attach("a2", "image.png", "", []byte("two"))
	g.multica.attach("a3", "../../etc/passwd", "", []byte("three"))
	g.daemon.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	g.start(&memJournal{})
	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })
	var paths []string
	for _, r := range g.createdResources(0) {
		paths = append(paths, r["mount_path"].(string))
	}
	if got := strings.Join(paths, ","); got != "/data/attachments/image.png,/data/attachments/image-2.png,/data/attachments/.._.._etc_passwd" {
		t.Fatalf("mount paths = %s", got)
	}
}

func TestAContinuedSessionGetsOnlyTheAttachmentsItLacks(t *testing.T) {
	g := newAttRig(t)
	g.multica.attach("a1", "one.txt", "", []byte("first"))
	first := bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`)
	g.daemon.enqueue(first)
	g.start(&memJournal{}, bridgeWithMCP)
	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })
	finishTurn(g, "sess_1", "done")
	eventually(t, "completion", func() bool { return g.daemon.taskStatus("task-1") == "completed" })

	// A comment later brings a second attachment; the first is still there.
	g.multica.attach("a2", "two.txt", "c-2", []byte("second"))
	second := bridgeTask("task-2", `{"oma_agent_id":"agent_1"}`)
	second.PriorSessionID, second.TriggerCommentID = "sess_1", "c-2"
	g.daemon.enqueue(second)
	eventually(t, "the follow-up message", func() bool {
		g.sessions.mu.Lock()
		defer g.sessions.mu.Unlock()
		return len(g.sessions.sends) == 1
	})
	g.oma.mu.Lock()
	defer g.oma.mu.Unlock()
	if strings.Join(g.oma.fileUploads, ",") != "a1__one.txt,a2__two.txt" {
		t.Fatalf("OMA uploads = %v; the first attachment must not be uploaded again", g.oma.fileUploads)
	}
	added := g.oma.added["sess_1"]
	if len(added) != 1 || added[0].FileID != "file_2" || added[0].MountPath != "/data/attachments/two.txt" || added[0].Type != "file" {
		t.Fatalf("resources added to the live session = %+v", added)
	}
	g.sessions.mu.Lock()
	defer g.sessions.mu.Unlock()
	if len(g.sessions.creates) != 1 {
		t.Fatalf("creates = %d; the follow-up must continue the session", len(g.sessions.creates))
	}
	if sent := g.sessions.sends[0]; !strings.Contains(sent, "/data/attachments/one.txt") || !strings.Contains(sent, "/data/attachments/two.txt") {
		t.Fatalf("the follow-up lists %q; it must name every attachment", sent)
	}
}

func TestAddingToAContinuedSessionIsRepeatable(t *testing.T) {
	om, omSrv := newAttOMA(t, nil)
	s := &Sessions{client: newClient("OMA", omSrv.URL, "k", "")}
	files := []FileResource{{FileID: "file_1", MountPath: "/data/attachments/a.txt"}, {FileID: "file_2", MountPath: "/data/attachments/b.txt"}}
	for range 2 {
		if err := s.attachToSession(context.Background(), "sess_1", files); err != nil {
			t.Fatal(err)
		}
	}
	if got := om.added["sess_1"]; len(got) != 2 {
		t.Fatalf("added = %+v", got)
	}
}

// ---- out of the sandbox -------------------------------------------------------

// outRig is a bridge that holds a task's credential and a run whose turn has
// ended, to drive sendFiles directly.
type outRig struct {
	t       *testing.T
	multica *attMultica
	oma     *attOMA
	b       *Bridge
	run     *Run
}

func newOutRig(t *testing.T) *outRig {
	t.Helper()
	om, omSrv := newAttOMA(t, nil)
	mu, muSrv := newAttMultica(t, http.NotFoundHandler())
	journal := &memJournal{}
	b := newTestBridge(t, muSrv.URL, omSrv.URL, journal)
	s, err := Open(context.Background(), b.cfg.Conn, journal.load, journal.store, b.cfg.Sessions)
	if err != nil {
		t.Fatal(err)
	}
	b.sessions = s
	task := testTask("task-1", "")
	b.holdTaskFiles(&task)
	old := outputsGrace
	outputsGrace = 0
	t.Cleanup(func() { outputsGrace = old })
	return &outRig{t: t, multica: mu, oma: om, b: b, run: &Run{TaskID: "task-1", SessionID: "sess_1", State: RunFinished}}
}

func (g *outRig) send() (string, bool, error) {
	return g.b.sendFiles(context.Background(), g.run)
}

func TestARecordedFileIsUploadedToItsTargetAndSettled(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("# Report"))
	g.oma.output("sess_1", "scratch.txt", []byte("never recorded"))
	g.multica.intent("i1", "/mnt/session/outputs/report.md", "comment", "c-1")
	g.multica.intent("i2", "/mnt/session/outputs/ghost.md", "issue", "iss-1")

	notes, done, err := g.send()
	if err != nil || !done {
		t.Fatalf("send = %q, %v, %v", notes, done, err)
	}
	g.multica.mu.Lock()
	defer g.multica.mu.Unlock()
	if len(g.multica.uploads) != 1 {
		t.Fatalf("uploads = %+v; only the recorded file with a file goes", g.multica.uploads)
	}
	up := g.multica.uploads[0]
	if up.Filename != "report.md" || string(up.Data) != "# Report" || up.Fields["comment_id"] != "c-1" || up.Auth != "Bearer mat_task_task-1" {
		t.Fatalf("upload = %+v; want the file for comment c-1 with the task's credential", up)
	}
	if got := g.oma.outputReads; len(got) != 1 || got[0] != "report.md" {
		t.Fatalf("outputs read = %v; a file nobody recorded must not be fetched", got)
	}
	if *g.multica.intents[0].Outcome != "uploaded" || *g.multica.intents[0].ResultID != "00000000-0000-4000-8000-000000000001" {
		t.Fatalf("intent 1 = %+v", g.multica.intents[0])
	}
	if *g.multica.intents[1].Outcome != "skipped" {
		t.Fatalf("intent 2 = %+v", g.multica.intents[1])
	}
	if want := "Files that were not uploaded:\n- \"/mnt/session/outputs/ghost.md\": no such file in /mnt/session/outputs when the turn ended"; notes != want {
		t.Fatalf("notes = %q, want %q", notes, want)
	}
}

func TestFilesWithoutAnIntentAreNotUploaded(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("x"))
	notes, done, err := g.send()
	if err != nil || !done || notes != "" || g.multica.uploadCount() != 0 || len(g.oma.outputReads) != 0 {
		t.Fatalf("send = %q, %v, %v; uploads = %d", notes, done, err, g.multica.uploadCount())
	}
}

func TestAnUploadWhoseSettlementFailedIsNotRepeated(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("x"))
	g.multica.intent("i1", "/mnt/session/outputs/report.md", "issue", "iss-1")
	g.multica.settleFails = 2

	for attempt := 1; ; attempt++ {
		_, done, err := g.send()
		if err == nil && done {
			break
		}
		if attempt > 5 {
			t.Fatalf("never done: %v", err)
		}
	}
	if g.multica.uploadCount() != 1 || len(g.oma.outputReads) != 1 {
		t.Fatalf("uploads = %d, reads = %d", g.multica.uploadCount(), len(g.oma.outputReads))
	}
	if got := g.multica.outcomes()["i1"]; got != "uploaded" {
		t.Fatalf("outcome = %q", got)
	}
	// A later pass, as after a restart of the step, finds it settled.
	if _, done, err := g.send(); err != nil || !done || g.multica.uploadCount() != 1 {
		t.Fatalf("a settled intent was sent again: uploads = %d", g.multica.uploadCount())
	}
}

func TestSettledIntentsAreNeverReadAgain(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("x"))
	in := g.multica.intent("i1", "/mnt/session/outputs/report.md", "issue", "iss-1")
	done, outcome := "2026-01-01T00:00:00Z", "uploaded"
	in.SettledAt, in.Outcome = &done, &outcome
	if notes, ok, err := g.send(); err != nil || !ok || notes != "" || g.multica.uploadCount() != 0 {
		t.Fatalf("send = %q, %v, %v, uploads %d", notes, ok, err, g.multica.uploadCount())
	}
}

func TestARestartedBridgeCannotUploadAndSaysSo(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("x"))
	g.multica.intent("i1", "/mnt/session/outputs/report.md", "issue", "iss-1")
	delete(g.b.files, "task-1") // the credential died with the process

	notes, done, err := g.send()
	if err != nil || !done || g.multica.uploadCount() != 0 {
		t.Fatalf("send = %q, %v, %v, uploads %d", notes, done, err, g.multica.uploadCount())
	}
	if !strings.Contains(notes, "the bridge restarted") || !strings.Contains(notes, "report.md") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestSkillIntentsImportAnArchiveAndRefuseOtherFiles(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "my-skill.zip", []byte("PK-zip"))
	g.oma.output("sess_1", "notes.txt", []byte("not an archive"))
	g.multica.intent("i1", "/mnt/session/outputs/my-skill.zip", "skill", "")
	g.multica.intent("i2", "/mnt/session/outputs/notes.txt", "skill", "")
	g.multica.intent("i3", "/mnt/session/outputs/my-skill", "skill", "")
	g.multica.intent("i4", "/mnt/session/outputs/sub/x.png", "issue", "iss-1")

	notes, done, err := g.send()
	if err != nil || !done {
		t.Fatalf("send = %q, %v, %v", notes, done, err)
	}
	g.multica.mu.Lock()
	defer g.multica.mu.Unlock()
	if len(g.multica.skillImports) != 1 || g.multica.skillImports[0].Filename != "my-skill.zip" || string(g.multica.skillImports[0].Data) != "PK-zip" || len(g.multica.uploads) != 0 {
		t.Fatalf("skill imports = %+v, uploads = %+v", g.multica.skillImports, g.multica.uploads)
	}
	if *g.multica.intents[0].Outcome != "uploaded" || *g.multica.intents[0].ResultID != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("skill intent = %+v", g.multica.intents[0])
	}
	for _, want := range []string{"notes.txt\": a skill is imported from a .skill or .zip archive", "my-skill\": a skill is imported from a .skill or .zip archive", "sub/x.png\": only files directly in /mnt/session/outputs are collected"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes lack %q:\n%s", want, notes)
		}
	}
}

func TestChatReplyUploadsAreTiedToTheTask(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "chart.png", []byte("png"))
	g.multica.intent("i1", "/mnt/session/outputs/chart.png", "chat_reply", "")
	if _, done, err := g.send(); err != nil || !done {
		t.Fatalf("send = %v, %v", done, err)
	}
	g.multica.mu.Lock()
	defer g.multica.mu.Unlock()
	if len(g.multica.uploads) != 1 || g.multica.uploads[0].Fields["task_id"] != "task-1" {
		t.Fatalf("uploads = %+v", g.multica.uploads)
	}
}

func TestAFileOverTheSizeLimitIsReportedNotFetched(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "big.bin", []byte("x"))
	g.oma.outputs["sess_1"][0].SizeBytes = maxOutboundFileBytes + 1
	g.multica.intent("i1", "/mnt/session/outputs/big.bin", "issue", "iss-1")
	notes, done, err := g.send()
	if err != nil || !done || len(g.oma.outputReads) != 0 || !strings.Contains(notes, "too large: 25.0 MB, limit 25.0 MB") {
		t.Fatalf("send = %q, %v, %v, reads %v", notes, done, err, g.oma.outputReads)
	}
}

func TestAFileNotCollectedYetIsWaitedFor(t *testing.T) {
	g := newOutRig(t)
	outputsGrace = time.Hour
	g.multica.intent("i1", "/mnt/session/outputs/late.md", "issue", "iss-1")
	if notes, done, err := g.send(); err != nil || done || notes != "" {
		t.Fatalf("first pass = %q, %v, %v; the intent must wait for the collection", notes, done, err)
	}
	if len(g.multica.outcomes()) != 0 {
		t.Fatal("the intent was settled while the file may still arrive")
	}
	g.oma.output("sess_1", "late.md", []byte("here now"))
	if notes, done, err := g.send(); err != nil || !done || notes != "" || g.multica.uploadCount() != 1 {
		t.Fatalf("second pass = %q, %v, %v, uploads %d", notes, done, err, g.multica.uploadCount())
	}
}

func TestAnUploadThatKeepsFailingIsSkippedAfterTheAttemptLimit(t *testing.T) {
	g := newOutRig(t)
	g.oma.output("sess_1", "report.md", []byte("x"))
	g.multica.intent("i1", "/mnt/session/outputs/report.md", "issue", "iss-1")
	g.multica.uploadStatus = http.StatusBadGateway
	var notes string
	for attempt := 1; attempt <= maxIntentAttempts; attempt++ {
		var done bool
		var err error
		notes, done, err = g.send()
		if attempt < maxIntentAttempts && (err == nil || done) {
			t.Fatalf("attempt %d = %v, %v; want a retry", attempt, done, err)
		}
		if attempt == maxIntentAttempts && (err != nil || !done) {
			t.Fatalf("attempt %d = %v, %v; want the intent skipped", attempt, done, err)
		}
	}
	if !strings.Contains(notes, "the transfer failed 5 times") {
		t.Fatalf("notes = %q", notes)
	}
}

func TestARefusedUploadIsFinalNotRetried(t *testing.T) {
	g2 := newOutRig(t)
	g2.oma.output("sess_1", "report.md", []byte("x"))
	g2.multica.intent("i1", "/mnt/session/outputs/report.md", "issue", "iss-1")
	g2.multica.uploadStatus = http.StatusForbidden
	if notes, done, err := g2.send(); err != nil || !done || !strings.Contains(notes, "Multica refused the transfer (HTTP 403)") {
		t.Fatalf("a refused upload = %q, %v, %v; it is final, not retried", notes, done, err)
	}
}

// The whole path: the turn ends, the bridge uploads before it completes the
// task, and the reply carries the notice.
func TestTheReplyOfACompletedTaskNamesFilesThatDidNotArrive(t *testing.T) {
	g := newAttRig(t)
	old := outputsGrace
	outputsGrace = 0
	t.Cleanup(func() { outputsGrace = old })
	g.daemon.enqueue(bridgeTask("task-1", `{"oma_agent_id":"agent_1"}`))
	g.multica.intent("i1", "/mnt/session/outputs/report.md", "comment", "c-1")
	g.multica.intent("i2", "/mnt/session/outputs/missing.md", "issue", "iss-1")
	g.oma.output("sess_1", "report.md", []byte("# done"))
	g.start(&memJournal{})
	eventually(t, "the session", func() bool { return g.sessions.session("sess_1") != nil })
	finishTurn(g, "sess_1", "all done")
	eventually(t, "completion", func() bool { return g.daemon.taskStatus("task-1") == "completed" })

	complete := g.daemon.called("POST /api/daemon/tasks/task-1/complete")
	if len(complete) != 1 {
		t.Fatalf("complete = %v", complete)
	}
	output, _ := complete[0]["output"].(string)
	if !strings.HasPrefix(output, "all done\n\nFiles that were not uploaded:\n") || !strings.Contains(output, "missing.md") || strings.Contains(output, "report.md") {
		t.Fatalf("output = %q", output)
	}
	if g.multica.uploadCount() != 1 || g.multica.outcomes()["i1"] != "uploaded" || g.multica.outcomes()["i2"] != "skipped" {
		t.Fatalf("uploads = %d, outcomes = %v", g.multica.uploadCount(), g.multica.outcomes())
	}
}
