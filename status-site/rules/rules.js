// Shows the list under one heading of the contributing guide on main, so the
// rules are written in one place and this page never needs a deploy to keep up.
(() => {
  const HEADING = "### The rules triage follows";
  const SOURCE =
    "https://raw.githubusercontent.com/PrefectHQ/fastmcp/main/docs/development/contributing.mdx";
  const GUIDE = "https://gofastmcp.com/development/contributing";

  // the first bulleted list after the heading, one string per bullet
  function rulesIn(guide) {
    const lines = guide.split("\n");
    const start = lines.findIndex((line) => line.trim() === HEADING);
    const rules = [];
    if (start < 0) return rules;
    for (const line of lines.slice(start + 1)) {
      if (/^#/.test(line)) break;
      if (/^[-*] /.test(line)) rules.push(line.slice(2).trim());
      else if (rules.length && /^\s+\S/.test(line)) rules[rules.length - 1] += ` ${line.trim()}`;
      else if (rules.length && line.trim()) break;
    }
    return rules;
  }

  // A rule that opens in bold has a title, and the rest of it goes underneath. Markdown
  // links become links, and other bold and code marks are dropped. All of it goes in as text.
  function write(li, rule) {
    const [, title, rest] = rule.match(/^\*\*(.+?)\*\*:?\s*(.*)$/) ?? [null, "", rule];
    const box = document.createElement("div");
    const text = document.createElement("p");
    if (title) {
      const heading = document.createElement("h2");
      heading.textContent = title.replace(/\.$/, "");
      box.append(heading);
    }
    const plain = (s) => s.replace(/\*\*|`/g, "");
    for (const part of rest.split(/(\[[^\]]+\]\([^)\s]+\))/)) {
      const match = part.match(/^\[([^\]]+)\]\(([^)\s]+)\)$/);
      if (!match) {
        text.append(plain(part));
        continue;
      }
      const url = new URL(match[2], GUIDE);
      const a = document.createElement("a");
      if (url.protocol === "https:") a.href = url.href;
      a.textContent = plain(match[1]);
      text.append(a);
    }
    box.append(text);
    li.append(box);
  }

  async function show() {
    const notice = document.getElementById("notice");
    try {
      const response = await fetch(SOURCE, { cache: "no-store" });
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      const rules = rulesIn(await response.text());
      if (!rules.length) throw new Error("no list under the heading");
      document.getElementById("rules").replaceChildren(
        ...rules.map((rule) => {
          const li = document.createElement("li");
          write(li, rule);
          return li;
        }),
      );
      notice.hidden = true;
    } catch (error) {
      console.error(error);
      notice.textContent = "The rules couldn't be read just now. The contributing guide below has them.";
    }
  }
  show();
})();
