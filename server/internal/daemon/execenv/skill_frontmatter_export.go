package execenv

// EnsureSkillFrontmatter gives SKILL.md content the frontmatter the daemon
// writes for it: a `name` equal to slug, and the rest kept. Runtimes that
// package skills themselves use it so every runtime sees the same SKILL.md.
func EnsureSkillFrontmatter(content, slug, description string) string {
	return ensureSkillFrontmatter(content, slug, description)
}
