package omaruntime

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"
)

// fakeSkill is an OMA skill: versions are the files each held, by path.
type fakeSkill struct {
	id, display string
	versions    []map[string]string
}

func (s *fakeSkill) latest() string { return fmt.Sprintf("v%d", len(s.versions)) }

// fakeAgent is what GET /agents/{id} answers; an agent a test never set up
// has a default model and no skills.
type fakeAgent struct {
	model  string
	skills []SkillRef
}

// skillUploads counts POSTs that carry a package: skill creates and versions.
func (f *fakeOMA) skillUploads() (creates, versions int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.skillCreates, f.versionCreates
}

func (f *fakeOMA) setAgent(id, model string, skills ...SkillRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.agents == nil {
		f.agents = map[string]*fakeAgent{}
	}
	f.agents[id] = &fakeAgent{model: model, skills: skills}
}

func (f *fakeOMA) skillByLabel(label string) *fakeSkill {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.skills {
		if s.display == label {
			return s
		}
	}
	return nil
}

func (f *fakeOMA) agentAPI(w http.ResponseWriter, id string) {
	a := f.agents[id]
	if a == nil {
		a = &fakeAgent{model: "claude-default"}
	}
	skills := a.skills
	if skills == nil {
		skills = []SkillRef{}
	}
	json.NewEncoder(w).Encode(map[string]any{"id": id, "type": "agent", "model": map[string]any{"id": a.model}, "skills": skills})
}

// uploadedFiles reads a multipart skill upload: the files by path under the
// package's directory, and the directory.
func uploadedFiles(r *http.Request) (dir string, files map[string]string, display string, err error) {
	if err = r.ParseMultipartForm(8 << 20); err != nil {
		return
	}
	display = r.FormValue("display_name")
	files = map[string]string{}
	for _, fh := range r.MultipartForm.File["files[]"] {
		// Part.FileName drops the directory; the raw header keeps it.
		_, params, _ := mime.ParseMediaType(fh.Header.Get("Content-Disposition"))
		d, rel, _ := strings.Cut(params["filename"], "/")
		if dir != "" && d != dir {
			err = fmt.Errorf("files do not share a directory")
			return
		}
		dir = d
		f, _ := fh.Open()
		b, _ := io.ReadAll(f)
		f.Close()
		files[rel] = string(b)
	}
	return
}

func (f *fakeOMA) skillAPI(w http.ResponseWriter, r *http.Request, parts []string) {
	if f.skills == nil {
		f.skills = map[string]*fakeSkill{}
	}
	info := func(s *fakeSkill) map[string]any {
		return map[string]any{"id": s.id, "display_name": s.display, "latest_version_id": s.latest(), "type": "skill", "source": map[string]string{"type": "custom"}}
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodPost:
		_, files, display, err := uploadedFiles(r)
		if err != nil || files["SKILL.md"] == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.skillCreates++
		s := &fakeSkill{id: fmt.Sprintf("skill_%d", len(f.skills)+1), display: display, versions: []map[string]string{files}}
		f.skills[s.id] = s
		json.NewEncoder(w).Encode(info(s))
	case len(parts) == 1 && r.Method == http.MethodGet:
		if r.URL.Query().Get("source") != "custom" {
			f.t.Errorf("skill listing without source=custom: %s", r.URL.RawQuery)
		}
		var ids []string
		for id := range f.skills {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		data := []map[string]any{}
		for _, id := range ids {
			data = append(data, info(f.skills[id]))
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data, "next_page": nil})
	case len(parts) >= 2 && f.skills[parts[1]] == nil:
		http.Error(w, `{"type":"error"}`, http.StatusNotFound)
	case len(parts) == 2 && r.Method == http.MethodGet:
		json.NewEncoder(w).Encode(info(f.skills[parts[1]]))
	case len(parts) == 3 && parts[2] == "versions" && r.Method == http.MethodPost:
		_, files, _, err := uploadedFiles(r)
		if err != nil || files["SKILL.md"] == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.versionCreates++
		s := f.skills[parts[1]]
		s.versions = append(s.versions, files)
		json.NewEncoder(w).Encode(map[string]any{"id": s.latest(), "skill_id": s.id, "type": "skill_version"})
	case len(parts) == 5 && parts[2] == "versions" && parts[4] == "content" && r.Method == http.MethodGet:
		s := f.skills[parts[1]]
		var n int
		fmt.Sscanf(parts[3], "v%d", &n)
		if n < 1 || n > len(s.versions) {
			http.Error(w, `{"type":"error"}`, http.StatusNotFound)
			return
		}
		f.downloads++
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for path, content := range s.versions[n-1] {
			e, _ := zw.Create("skill-dir/" + path)
			io.WriteString(e, content)
		}
		zw.Close()
		w.Header().Set("Content-Type", "application/zip")
		w.Write(buf.Bytes())
	default:
		http.NotFound(w, r)
	}
}
