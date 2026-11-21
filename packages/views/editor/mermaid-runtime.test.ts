import mermaid from "mermaid";
import { describe, expect, it } from "vitest";

describe("installed Mermaid", () => {
  it("parses the flowchart and sequence diagrams supported by the editor", async () => {
    mermaid.initialize({ startOnLoad: false, securityLevel: "strict" });

    await expect(mermaid.parse("flowchart LR\n  A --> B")).resolves.toMatchObject({
      diagramType: "flowchart-v2",
    });
    await expect(mermaid.parse("sequenceDiagram\n  Alice->>Bob: Hello")).resolves.toMatchObject({
      diagramType: "sequence",
    });
  });
});
