import { render } from "@testing-library/react"
import ReactMarkdown from "react-markdown"
import { remarkMath } from "./remark-math"
import { describe, expect, it } from "vitest"
import { rehypeMath } from "./rehype-math"

function renderMarkdown(source: string) {
  return render(
    <ReactMarkdown remarkPlugins={[remarkMath]} rehypePlugins={[rehypeMath]}>
      {source}
    </ReactMarkdown>,
  ).container
}

describe("markdown math", () => {
  it("renders inline, display and fenced math without dropping neighboring content", () => {
    const container = renderMarkdown("Before $x^2$ after\n\n$$\ny^2\n$$\n\n```math\nz^2\n```")

    expect(container.querySelectorAll(".katex")).toHaveLength(3)
    expect(container.querySelectorAll(".katex-display")).toHaveLength(2)
    expect(container.querySelector("pre")).toBeNull()
    expect(container).toHaveTextContent("Before")
    expect(container).toHaveTextContent("after")
  })

  it("retains a readable fallback for an invalid formula", () => {
    const formula = "\\unknownmathcommand"
    const container = renderMarkdown("Before $" + formula + "$ after")
    expect(container).toHaveTextContent(formula)
    expect(container).toHaveTextContent("after")
  })
})
