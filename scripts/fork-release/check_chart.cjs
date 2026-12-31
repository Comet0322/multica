const assert = require("node:assert/strict");
const { readFileSync, readdirSync } = require("node:fs");
const { createRequire } = require("node:module");
const { join } = require("node:path");

const [root, parent, child, ...owners] = process.argv.slice(2);
const installed = join(root, "node_modules", ".pnpm");
const entries = readdirSync(installed);
const readPackage = (path) => JSON.parse(readFileSync(path, "utf8"));
for (const owner of owners) {
  const separator = owner.lastIndexOf("@");
  const name = owner.slice(0, separator);
  const coordinate = owner.replace("/", "+");
  const instances = entries.filter((entry) => entry === coordinate || entry.startsWith(coordinate + "_"));
  assert.ok(instances.length > 0, `No installed packages for ${owner}`);
  for (const instance of instances) {
    const metadata = join(installed, instance, "node_modules", name, "package.json");
    assert.equal(readPackage(metadata).version, owner.slice(separator + 1));
    const resolve = createRequire(metadata);
    assert.equal(readPackage(resolve.resolve("reselect/package.json")).version, child, owner);
  }
}

const ui = createRequire(join(root, "packages/ui", "package.json"));
const { JSDOM } = ui("jsdom");
const dom = new JSDOM("<!doctype html><html><body></body></html>", { pretendToBeVisual: true });
globalThis.window = dom.window;
globalThis.document = dom.window.document;
globalThis.HTMLElement = dom.window.HTMLElement;
globalThis.SVGElement = dom.window.SVGElement;
const { render, cleanup } = ui("@testing-library/react");
for (const workspace of ["packages/ui", "packages/views"]) {
  const resolve = createRequire(join(root, workspace, "package.json"));
  assert.equal(readPackage(resolve.resolve("recharts/package.json")).version, parent);
  const React = resolve("react");
  const { Bar, BarChart, XAxis } = resolve("recharts");
  const { container } = render(
    React.createElement(BarChart, { width: 320, height: 200, accessibilityLayer: true, data: [{ day: "Monday", total: 2 }] },
      React.createElement(XAxis, { dataKey: "day" }),
      React.createElement(Bar, { dataKey: "total", isAnimationActive: false }),
    ),
  );
  assert.ok(container.querySelector('svg[width="320"][height="200"][role="application"]'));
  assert.ok(container.querySelector(".recharts-bar-rectangle path"));
  cleanup();
}
dom.window.close();
