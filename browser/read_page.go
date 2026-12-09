package browser

var browserReadPageScripts = map[string]string{
	"text":     boundedPageRead(`return document.body?.innerText ?? "";`),
	"html":     boundedPageRead(browserReadHTML),
	"links":    boundedPageRead(browserReadLinks),
	"markdown": boundedPageRead(browserReadMarkdown),
}

func boundedPageRead(body string) string {
	return `(() => {
  const text = (() => {` + body + `})();
  return text.length <= 65536 ? text : text.slice(0, 65536) + "\n[Page output truncated]";
})()`
}

const browserReadHTML = `
const copy = document.implementation.createHTMLDocument().importNode(document.documentElement, true);
for (const el of copy.querySelectorAll("script, style, template, noscript, iframe, object, embed, meta, link, input, textarea, select, [hidden], [aria-hidden='true']")) {
  el.remove();
}
for (const el of [copy, ...copy.querySelectorAll("*")]) {
  for (const attr of [...el.attributes]) {
    if (attr.name.startsWith("on") || attr.name === "srcdoc") el.removeAttribute(attr.name);
  }
}
return copy.outerHTML;`

const browserReadHTTPLink = `
const webLink = el => (el.protocol === "http:" || el.protocol === "https:") ? el.href : "";`

const browserReadLinks = browserReadHTTPLink + `
const links = new Set();
for (const el of document.querySelectorAll("a[href]")) {
  const href = webLink(el);
  if (href) links.add(href);
}
return [...links].join("\n");`

const browserReadMarkdown = browserReadHTTPLink + `
const escape = text => text.replace(/[\\\x60*_\[\]<>]/g, "\\$&");
const skip = "script, style, template, noscript, iframe, object, embed, input, textarea, select, [hidden], [aria-hidden='true']";
let visited = 0;
function render(node, depth) {
  if (++visited > 50000 || depth > 64) return "";
  if (node.nodeType === Node.TEXT_NODE) return escape(node.nodeValue.replace(/\s+/g, " "));
  if (node.nodeType !== Node.ELEMENT_NODE || node.matches(skip)) return "";
  const style = getComputedStyle(node);
  if (style.display === "none" || style.visibility === "hidden") return "";
  const tag = node.tagName.toLowerCase();
  if (tag === "br") return "\n";
  if (tag === "pre") return "\n\n" + node.innerText.split("\n").map(line => "    " + line).join("\n") + "\n\n";
  if (tag === "img") return escape(node.alt);

  let text = "";
  for (const child of node.childNodes) {
    text += render(child, depth + 1);
    if (visited > 50000 || text.length > 65536) break;
  }
  if (/^h[1-6]$/.test(tag)) return "\n\n" + "#".repeat(Number(tag[1])) + " " + text.trim() + "\n\n";
  if (tag === "a" && webLink(node)) return "[" + text.trim() + "](<" + webLink(node) + ">)";
  if (tag === "li") return "\n" + (node.parentElement?.tagName === "OL" ? "1. " : "- ") + text.trim();
  if (tag === "strong" || tag === "b") return "**" + text + "**";
  if (tag === "em" || tag === "i") return "*" + text + "*";
  if (["article", "div", "main", "ol", "p", "section", "ul"].includes(tag)) return "\n\n" + text.trim() + "\n\n";
  return text;
}
return document.body ? render(document.body, 0).trim().replace(/\n{3,}/g, "\n\n") : "";`
