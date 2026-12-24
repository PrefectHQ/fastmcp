const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

function element() {
  return {
    children: [],
    attributes: {},
    style: {},
    dataset: {},
    isConnected: true,
    clientWidth: 1000,
    append(...children) {
      this.children.push(...children);
    },
    replaceChildren(...children) {
      this.children = children;
    },
    setAttribute(name, value) {
      this.attributes[name] = String(value);
    },
    removeAttribute(name) {
      delete this.attributes[name];
    },
    addEventListener() {},
  };
}

function chartKit() {
  const observers = new Set();
  const window = {};
  const context = vm.createContext({
    window,
    document: {
      createElement: element,
      createElementNS: element,
      createTextNode: (text) => text,
    },
    addEventListener() {},
    ResizeObserver: class {
      constructor(callback) {
        this.callback = callback;
      }
      observe() {
        observers.add(this);
      }
      disconnect() {
        observers.delete(this);
      }
    },
  });
  vm.runInContext(
    fs.readFileSync(path.join(__dirname, "../status-site/release-site.js"), "utf8"),
    context,
  );
  return {
    stackChart: window.ReleaseSite.kit.stackChart,
    resize: () => [...observers].forEach((o) => o.callback()),
  };
}

test("resizing redraws the chart that is showing, not one it replaced", () => {
  const { stackChart, resize } = chartKit();
  const host = element();
  const spec = (label) => ({
    label,
    x: ["2026-12-19", "2026-12-20"],
    series: [{ key: "4.x", label: "4.x", color: "blue", values: [1, 2] }],
    onHover() {},
  });
  stackChart(host, spec("daily"));
  stackChart(host, spec("weekly"));

  host.clientWidth = 600;
  resize();

  const [svg] = host.children;
  assert.equal(svg.attributes["aria-label"], "weekly");
  assert.match(svg.attributes.viewBox ?? svg.attributes.width, /600/);
});
