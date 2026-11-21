import type { Extension } from "micromark-util-types"

export interface MathSyntaxOptions {
  singleDollarTextMath?: boolean | null
}

export function math(options?: MathSyntaxOptions | null): Extension
