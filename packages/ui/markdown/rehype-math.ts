import type { ElementContent, Root } from "hast"
import { fromHtmlIsomorphic } from "hast-util-from-html-isomorphic"
import { toText } from "hast-util-to-text"
import katex from "katex"
import { SKIP, visitParents } from "unist-util-visit-parents"
import type { VFile } from "vfile"

// Both markdown renderers run this after sanitization. KaTeX keeps its default
// untrusted input policy when it generates the final MathML and HTML.
export function rehypeMath() {
  return (tree: Root, file: VFile) => {
    visitParents(tree, "element", (element, ancestors) => {
      const classes = Array.isArray(element.properties.className) ? element.properties.className : []
      const languageMath = classes.includes("language-math")
      const display = classes.includes("math-display")
      if (!languageMath && !display && !classes.includes("math-inline")) return

      const wrapper = ancestors.at(-1)
      const fenced = languageMath && element.tagName === "code" && wrapper?.type === "element" && wrapper.tagName === "pre"
      const scope = fenced ? wrapper : element
      const parent = ancestors.at(fenced ? -2 : -1)
      if (!parent) return

      const expression = toText(scope, { whitespace: "pre" })
      const displayMode = fenced || display
      let content: ElementContent[]
      try {
        const markup = katex.renderToString(expression, { displayMode, throwOnError: true, trust: false })
        content = mathElements(markup)
      } catch (cause) {
        const error = cause instanceof Error ? cause : new Error(String(cause))
        file.message("Could not render math with KaTeX", {
          ancestors: [...ancestors, element],
          cause: error,
          place: element.position,
          ruleId: error.name.toLowerCase(),
          source: "rehype-katex",
        })
        try {
          const markup = katex.renderToString(expression, { displayMode, strict: "ignore", throwOnError: false, trust: false })
          content = mathElements(markup)
        } catch {
          content = [{
            type: "element",
            tagName: "span",
            properties: { className: ["katex-error"], style: "color:#cc0000", title: String(error) },
            children: [{ type: "text", value: expression }],
          }]
        }
      }
      parent.children.splice(parent.children.indexOf(scope), 1, ...content)
      return SKIP
    })
  }
}

function mathElements(markup: string): ElementContent[] {
  return fromHtmlIsomorphic(markup, { fragment: true }).children.filter(
    (node) => node.type === "element" || node.type === "text" || node.type === "comment",
  )
}
