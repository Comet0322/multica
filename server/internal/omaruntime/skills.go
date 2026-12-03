package omaruntime

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/multica-ai/multica/server/internal/daemon/execenv"
	skillpkg "github.com/multica-ai/multica/server/internal/skill"
)

// SkillRef pins one skill version on a session, as OMA's agent override
// `skills` takes it.
type SkillRef struct {
	Type    string `json:"type"`
	SkillID string `json:"skill_id"`
	Version string `json:"version"`
}

// SkillFile is one file of a skill package, path relative to its root.
type SkillFile struct {
	Path    string
	Content string
}

// SkillBundle is one Multica skill as OMA's skills API takes it: a package
// with SKILL.md first, named and described in its frontmatter, plus the
// skill's supporting files. Digest identifies the package's content, so an
// unchanged skill is never uploaded twice.
type SkillBundle struct {
	// Key is the Multica identity: "workspace:<skill id>", or
	// "builtin:<name>" for the skills the server ships.
	Key string
	// Slug is the package's directory and the `name` of its SKILL.md.
	Slug   string
	Files  []SkillFile
	Digest string
}

// label is the display name the OMA skill is stored under; it is how a
// bridge that lost its memory finds the skill it uploaded before.
func (b SkillBundle) label() string { return "multica:" + b.Key }

// skillKey is the Multica identity of a claimed skill.
func skillKey(s ClaimedSkill) string {
	if s.ID == "" {
		return "builtin:" + s.Name
	}
	return "workspace:" + s.ID
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// maxSlug is OMA's limit on a skill's name.
const maxSlug = 64

// skillSlug names a skill's package: lowercase letters, digits and single
// hyphens, at most maxSlug long, distinct from the slugs already taken.
func skillSlug(name string, taken map[string]bool) string {
	trim := func(s string) string { return strings.Trim(s, "-") }
	base := trim(nonSlug.ReplaceAllString(strings.ToLower(name), "-"))
	if base == "" {
		base = "skill"
	}
	slug := trim(truncate(base, maxSlug))
	for n := 2; taken[slug]; n++ {
		suffix := fmt.Sprintf("-%d", n)
		slug = trim(truncate(base, maxSlug-len(suffix))) + suffix
	}
	taken[slug] = true
	return slug
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// BuildSkillBundles turns the skills of a claim into OMA packages. It is
// pure: the same skills give the same bundles and digests. SKILL.md gets the
// frontmatter OMA requires (the daemon's own rule for `name`, and a
// description), a file that would shadow SKILL.md is dropped, and a path that
// could leave the package fails the whole claim.
func BuildSkillBundles(skills []ClaimedSkill) ([]SkillBundle, error) {
	var bundles []SkillBundle
	seen, taken := map[string]bool{}, map[string]bool{}
	for _, s := range skills {
		key := skillKey(s)
		if seen[key] {
			continue
		}
		seen[key] = true
		slug := skillSlug(s.Name, taken)
		md := execenv.EnsureSkillFrontmatter(s.Content, slug, s.Description)
		if _, description := skillpkg.ParseSkillFrontmatter(md); strings.TrimSpace(description) == "" {
			fallback, _ := json.Marshal(firstNonEmpty(strings.TrimSpace(s.Description), "Multica skill "+s.Name))
			md = "---\nname: " + slug + "\ndescription: " + string(fallback) + "\n---\n\n" + execenv.SkillBody(md)
		}
		files := []SkillFile{{Path: "SKILL.md", Content: md}}
		paths := map[string]bool{"SKILL.md": true}
		for _, f := range s.Files {
			if skillpkg.IsReservedContentPath(f.Path) {
				continue
			}
			if !skillpkg.IsSafeFilePath(f.Path) {
				return nil, fmt.Errorf("skill %q has a file path that is not allowed: %q", s.Name, f.Path)
			}
			if paths[f.Path] {
				return nil, fmt.Errorf("skill %q lists the file %q twice", s.Name, f.Path)
			}
			paths[f.Path] = true
			files = append(files, SkillFile{Path: f.Path, Content: f.Content})
		}
		sort.SliceStable(files[1:], func(i, j int) bool { return files[1+i].Path < files[1+j].Path })
		bundles = append(bundles, SkillBundle{Key: key, Slug: slug, Files: files, Digest: skillDigest(slug, files)})
	}
	return bundles, nil
}

func skillDigest(slug string, files []SkillFile) string {
	h := sha256.New()
	fmt.Fprintf(h, "multica-oma-skill-v1\x00%s\x00", slug)
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00%s\x00", f.Path, len(f.Content), f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SkillSync keeps OMA's skills in step with the Multica skills runs use. It
// remembers what it uploaded, by digest, and after a restart finds its skills
// again by display name and compares their content, so a restart does not
// upload what OMA already holds either. One bridge loop owns it.
type SkillSync struct {
	client *Client
	known  map[string]syncedSkill
}

type syncedSkill struct{ id, version, digest string }

func newSkillSync(c *Client) *SkillSync {
	return &SkillSync{client: c, known: map[string]syncedSkill{}}
}

// Ensure returns the OMA skill version that holds the bundle, creating the
// skill or a new version only when OMA does not hold this content.
func (s *SkillSync) Ensure(ctx context.Context, b SkillBundle) (SkillRef, error) {
	ref := func(id, version string) SkillRef { return SkillRef{Type: "custom", SkillID: id, Version: version} }
	k := s.known[b.Key]
	if k.id != "" && k.digest == b.Digest {
		_, err := s.client.skill(ctx, k.id)
		if err == nil {
			return ref(k.id, k.version), nil
		}
		if !notFound(err) {
			return SkillRef{}, err
		}
		k = syncedSkill{} // deleted in OMA
	}
	if k.id == "" {
		found, err := s.find(ctx, b.label())
		if err != nil {
			return SkillRef{}, err
		}
		if found != nil {
			same, err := s.client.skillHolds(ctx, found.ID, found.LatestVersion, b)
			if err != nil {
				return SkillRef{}, err
			}
			if same {
				s.known[b.Key] = syncedSkill{found.ID, found.LatestVersion, b.Digest}
				return ref(found.ID, found.LatestVersion), nil
			}
			k.id = found.ID
		}
	}
	if k.id != "" {
		version, err := s.client.createSkillVersion(ctx, k.id, b)
		if err == nil {
			s.known[b.Key] = syncedSkill{k.id, version, b.Digest}
			return ref(k.id, version), nil
		}
		if !notFound(err) {
			return SkillRef{}, err
		}
	}
	created, err := s.client.createSkill(ctx, b)
	if err != nil {
		return SkillRef{}, err
	}
	s.known[b.Key] = syncedSkill{created.ID, created.LatestVersion, b.Digest}
	return ref(created.ID, created.LatestVersion), nil
}

// find returns the OMA skill stored under a display name, or nil.
func (s *SkillSync) find(ctx context.Context, label string) (*skillInfo, error) {
	q := url.Values{"limit": {"100"}, "source": {"custom"}}
	for range maxSkillPages {
		var page struct {
			Data     []skillInfo `json:"data"`
			NextPage *string     `json:"next_page"`
		}
		if err := s.client.call(ctx, http.MethodGet, "/skills?"+q.Encode(), nil, &page); err != nil {
			return nil, fmt.Errorf("list OMA skills: %w", err)
		}
		for i := range page.Data {
			if page.Data[i].DisplayName == label {
				return &page.Data[i], nil
			}
		}
		if page.NextPage == nil || *page.NextPage == "" {
			return nil, nil
		}
		q.Set("page", *page.NextPage)
	}
	return nil, fmt.Errorf("list OMA skills: more than %d pages; delete skills OMA no longer needs", maxSkillPages)
}

const maxSkillPages = 50

// skillInfo is an OMA skill as its API answers.
type skillInfo struct {
	ID            string `json:"id"`
	DisplayName   string `json:"display_name"`
	LatestVersion string `json:"latest_version_id"`
}

func (c *Client) skill(ctx context.Context, id string) (skillInfo, error) {
	var info skillInfo
	err := c.call(ctx, http.MethodGet, "/skills/"+url.PathEscape(id), nil, &info)
	return info, err
}

// skillForm is the multipart body of a skill upload: every file under the
// package's directory.
func skillForm(b SkillBundle, displayName string) (contentType string, body *bytes.Buffer, err error) {
	body = &bytes.Buffer{}
	w := multipart.NewWriter(body)
	if displayName != "" {
		if err := w.WriteField("display_name", displayName); err != nil {
			return "", nil, err
		}
	}
	for _, f := range b.Files {
		part, err := w.CreateFormFile("files[]", b.Slug+"/"+f.Path)
		if err != nil {
			return "", nil, err
		}
		if _, err := io.WriteString(part, f.Content); err != nil {
			return "", nil, err
		}
	}
	if err := w.Close(); err != nil {
		return "", nil, err
	}
	return w.FormDataContentType(), body, nil
}

func (c *Client) createSkill(ctx context.Context, b SkillBundle) (skillInfo, error) {
	contentType, body, err := skillForm(b, b.label())
	if err != nil {
		return skillInfo{}, err
	}
	var info skillInfo
	if err := c.send(ctx, http.MethodPost, "/skills", contentType, body, &info); err != nil {
		return skillInfo{}, fmt.Errorf("create OMA skill for %s: %w", b.Slug, err)
	}
	if info.ID == "" || info.LatestVersion == "" {
		return skillInfo{}, fmt.Errorf("create OMA skill for %s: answer has no ID or version", b.Slug)
	}
	return info, nil
}

// createSkillVersion uploads the bundle as the next version of a skill and
// returns the version's identifier. A skill OMA does not have is a 404 error
// the caller checks with notFound.
func (c *Client) createSkillVersion(ctx context.Context, id string, b SkillBundle) (string, error) {
	contentType, body, err := skillForm(b, "")
	if err != nil {
		return "", err
	}
	var version struct {
		ID string `json:"id"`
	}
	if err := c.send(ctx, http.MethodPost, "/skills/"+url.PathEscape(id)+"/versions", contentType, body, &version); err != nil {
		if notFound(err) {
			return "", err
		}
		return "", fmt.Errorf("create OMA skill version for %s: %w", b.Slug, err)
	}
	if version.ID == "" {
		return "", fmt.Errorf("create OMA skill version for %s: answer has no version", b.Slug)
	}
	return version.ID, nil
}

// maxSkillBytes bounds what a downloaded package may unpack to.
const maxSkillBytes = 32 << 20

// skillHolds reports whether a version of a skill holds exactly the bundle's
// files.
func (c *Client) skillHolds(ctx context.Context, id, version string, b SkillBundle) (bool, error) {
	var raw []byte
	err := c.call(ctx, http.MethodGet, "/skills/"+url.PathEscape(id)+"/versions/"+url.PathEscape(version)+"/content", nil, &raw)
	if notFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read OMA skill version: %w", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return false, nil
	}
	have, total := map[string]string{}, int64(0)
	for _, f := range archive.File {
		if f.FileInfo().IsDir() {
			continue
		}
		_, rel, ok := strings.Cut(f.Name, "/")
		if !ok {
			return false, nil
		}
		r, err := f.Open()
		if err != nil {
			return false, nil
		}
		content, err := io.ReadAll(io.LimitReader(r, maxSkillBytes+1))
		r.Close()
		if total += int64(len(content)); err != nil || total > maxSkillBytes {
			return false, nil
		}
		have[rel] = string(content)
	}
	if len(have) != len(b.Files) {
		return false, nil
	}
	for _, f := range b.Files {
		if content, ok := have[f.Path]; !ok || content != f.Content {
			return false, nil
		}
	}
	return true, nil
}
