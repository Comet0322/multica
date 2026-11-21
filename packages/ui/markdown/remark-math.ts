import { mathFromMarkdown, mathToMarkdown, type ToOptions } from "mdast-util-math"
import type { Processor } from "unified"
import { math } from "./micromark-math/syntax.js"

export { math as mathSyntax }

/** Register math syntax and mdast conversion. Rendering runs in rehypeMath. */
export function remarkMath(this: Processor, options: ToOptions = {}) {
  const data = this.data() as {
    micromarkExtensions?: ReturnType<typeof math>[]
    fromMarkdownExtensions?: ReturnType<typeof mathFromMarkdown>[]
    toMarkdownExtensions?: ReturnType<typeof mathToMarkdown>[]
  }
  const syntaxExtensions = (data.micromarkExtensions ??= [])
  const parseExtensions = (data.fromMarkdownExtensions ??= [])
  const serializeExtensions = (data.toMarkdownExtensions ??= [])
  syntaxExtensions.push(math(options))
  parseExtensions.push(mathFromMarkdown())
  serializeExtensions.push(mathToMarkdown(options))
}
