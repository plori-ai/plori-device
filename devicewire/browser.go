package devicewire

import (
	"encoding/json"
	"fmt"
)

// MetaLocalPage marks a browser_screenshot result that shows a page served on this computer,
// opened without the person's sign-ins.
const MetaLocalPage = "plori-device/local-page"

const (
	ToolBrowserNavigate        = "browser_navigate"
	ToolBrowserReadPage        = "browser_read_page"
	ToolBrowserBack            = "browser_back"
	ToolBrowserDescribe        = "browser_describe"
	ToolBrowserSettle          = "browser_settle"
	ToolBrowserDownloadInfo    = "browser_download_info"
	ToolBrowserScroll          = "browser_scroll"
	ToolBrowserExpand          = "browser_expand"
	ToolBrowserClick           = "browser_click"
	ToolBrowserUpload          = "browser_upload_files"
	ToolBrowserFill            = "browser_fill"
	ToolBrowserSelectOption    = "browser_select_option"
	ToolBrowserPressKey        = "browser_press_key"
	ToolBrowserNetworkRequests = "browser_network_requests"
	ToolBrowserConsoleMessages = "browser_console_messages"
	ToolBrowserScreenshot      = "browser_screenshot"
	ToolBrowserClose           = "browser_close"
)

// BrowserRequiredTools are the tools without which the Plori agent's browser loop cannot run.
var BrowserRequiredTools = []string{
	ToolBrowserDescribe, ToolBrowserSettle, ToolBrowserDownloadInfo, ToolBrowserScroll, ToolBrowserExpand,
	ToolBrowserClick, ToolBrowserFill, ToolBrowserNavigate, ToolBrowserSelectOption, ToolBrowserPressKey,
	ToolBrowserBack, ToolBrowserNetworkRequests, ToolBrowserConsoleMessages, ToolBrowserClose,
}

const MaxBrowserUploadFiles = 16

// The argument names of the browser tools, as the browser server advertises them in its
// input schemas.
const (
	ArgSelector          = "selector"
	ArgFiles             = "files"
	ArgLocalPath         = "local_path"
	ArgDownloadURL       = "download_url"
	ArgIncludeFileInputs = "include_file_inputs"
	ArgValue             = "value"
	ArgKey               = "key"
	ArgHoldMS            = "hold_ms"
	ArgURL               = "url"
	ArgFormat            = "format"
	ArgWaitFor           = "wait_for"
	ArgTimeoutSeconds    = "timeout_seconds"
)

const (
	BrowserNoRequests = "No network requests recorded."
	BrowserNoConsole  = "No console messages."
)

// BrowserElementNotFound is the failure text for a selector that matches nothing.
func BrowserElementNotFound(selector string) string { return "Error: Element not found: " + selector }

const BrowserDescribeScript = browserDescribeDOM + browserDescribeElements + browserVisibleElements + browserDescribeResult

const browserVisibleElements = "selected.filter(visible)"

const BrowserDeviceDescribeScript = browserDeviceElements + browserVisibleElements + browserDescribeResult

const BrowserUploadDescribeScript = browserDeviceElements + "selected.filter(el => visible(el) || el.matches('input[type=file]:enabled:not([webkitdirectory])'))" + browserDescribeResult

const browserDeviceElements = browserDescribeDOM + `
    if ((` + browserClosedDetails + `)(el)) return 'disclosure';` + browserDescribeElements

const browserClosedDetails = `(el) => {
  const details = el && el.parentElement;
  return el && el.tagName === 'SUMMARY' && details && details.tagName === 'DETAILS' &&
    !details.open && details.querySelector(':scope > summary') === el ? details : null;
}`

const browserDescribeDOM = `(() => {
  const SEL = 'a[href],button,input,select,textarea,summary,[role="button"],[role="link"],[role="checkbox"],[role="radio"],[role="switch"],[role="tab"],[role="menuitem"],[role="option"],[role="combobox"],[contenteditable="true"]';
  for (const el of document.querySelectorAll('[data-plori-el]')) el.removeAttribute('data-plori-el');
  const visibleNodes = new WeakSet();
  const selected = Array.from(document.querySelectorAll(SEL));
  const interactive = new WeakSet(selected);
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  // Visit each node at most once, sharing the result between page text and labels.
  // The caps bound work on pages with very large or deeply nested DOMs.
  const texts = new WeakMap();
  const pageParts = [];
  let pageLength = 0, visited = 0;
  const appendPage = (s) => {
    if (s && pageLength < 65536) {
      s = s.slice(0, 65536 - pageLength);
      pageParts.push(s);
      pageLength += s.length + 1;
    }
  };
  const labelledBy = (el) => clean((el.getAttribute('aria-labelledby') || '').split(/\s+/).map(id => {
    const target = id && document.getElementById(id);
    return target ? target.textContent : '';
  }).join(' '));
  const accessible = (el, alt) => clean(el.getAttribute('aria-label')) || labelledBy(el) || clean(alt) || clean(el.getAttribute('title'));
  const addPart = (parent, text, alt) => {
    if (!parent) return;
    if (parent.text.length < 512) parent.text += ' ' + text.slice(0, 512);
    if (!parent.alt && alt) parent.alt = alt;
  };
  if (document.body) {
    const stack = [{node: document.body, parent: null}];
    while (stack.length) {
      const frame = stack.pop(), node = frame.node;
      if (frame.exit) {
        const text = clean(frame.text), alt = frame.alt;
        if (interactive.has(node) && !text && !alt) {
          const name = accessible(node, '');
          if (name) appendPage(name);
        }
        if (interactive.has(node) || node.tagName === 'LABEL') texts.set(node, {text, alt});
        addPart(frame.parent, text, alt);
        continue;
      }
      if (visited >= 50000) continue;
      visited++;
      if (node.nodeType === 3) {
        const text = clean(node.nodeValue);
        if (text) appendPage(text);
        addPart(frame.parent, text, '');
        continue;
      }
      if (node.nodeType !== 1 || ['SCRIPT', 'STYLE', 'NOSCRIPT', 'TEMPLATE'].includes(node.tagName) || node.getAttribute('aria-hidden') === 'true') continue;
      const style = getComputedStyle(node);
      // checkVisibility is false for display:contents even when its children render.
      if (!node.checkVisibility({checkOpacity: true, checkVisibilityCSS: true})) {
        if (style.display !== 'contents' || style.visibility === 'hidden' || style.visibility === 'collapse' || Number(style.opacity) === 0) continue;
      }
      // A CSS clip rectangle can hide an element without changing its layout box.
      const clipStyle = style.clip;
      const clip = clipStyle && clipStyle !== 'auto' && clipStyle.match(/^rect\(\s*(-?[\d.]+)px\s*,\s*(-?[\d.]+)px\s*,\s*(-?[\d.]+)px\s*,\s*(-?[\d.]+)px\s*\)$/);
      if (clip && (Number(clip[2]) <= Number(clip[4]) || Number(clip[3]) <= Number(clip[1]))) continue;
      const overflow = style.overflow;
      const clippedOverflow = overflow === 'hidden' || (overflow !== 'visible' && (style.overflowX === 'hidden' || style.overflowY === 'hidden'));
      const clipPath = style.clipPath;
      if (clippedOverflow || (clipStyle && clipStyle !== 'auto') || (clipPath && clipPath !== 'none')) {
        const r = node.getBoundingClientRect();
        if (r.width === 0 && r.height === 0) continue;
      }
      visibleNodes.add(node);
      const alt = node.tagName === 'IMG' ? clean(node.getAttribute('alt')) : '';
      if (alt) appendPage(alt);
      const parent = {node, exit: true, parent: frame.parent, text: '', alt};
      stack.push(parent);
      const children = node.childNodes;
      for (let i = Math.min(children.length, 50000 - visited) - 1; i >= 0; i--) stack.push({node: children[i], parent});
    }
  }
  const visible = (el) => {
    const r = el.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) return false;
    if (visibleNodes.has(el)) return true;
    const s = getComputedStyle(el);
    return s.visibility !== 'hidden' && s.display !== 'none' && s.opacity !== '0';
  };
  const labelFor = (el) => {
    // A control's own text contains options, not its name.
    const control = ['INPUT', 'SELECT', 'TEXTAREA'].includes(el.tagName);
    const part = texts.get(el) || {text: '', alt: ''};
    let t = control ? accessible(el, part.alt) : part.text || accessible(el, part.alt);
    if (!t && el.id) {
      const lab = document.querySelector('label[for="' + CSS.escape(el.id) + '"]');
      if (lab) t = (texts.get(lab) || {}).text || '';
    }
    if (!t && el.closest('label')) t = (texts.get(el.closest('label')) || {}).text || '';
    if (!t) t = el.getAttribute('placeholder') || '';
    if (!t) t = el.getAttribute('title') || '';
    if (!t) t = el.getAttribute('name') || '';
    if (!t && el.tagName === 'A') t = el.getAttribute('href') || '';
    return clean(t);
  };
  const roleFor = (el) => {`

const browserDescribeElements = `
    const tag = el.tagName.toLowerCase();
    if (tag === 'input') return 'input:' + clean(el.getAttribute('type') || 'text').toLowerCase();
    if (tag === 'a') return 'link';
    if (tag === 'button' || tag === 'summary') return 'button';
    if (tag === 'select') return 'select';
    if (tag === 'textarea') return 'textarea';
    const r = el.getAttribute('role');
    return r ? clean(r) : tag;
  };
  const stateFor = (el) => {
    const bits = [];
    if (el.disabled || el.getAttribute('aria-disabled') === 'true') bits.push('disabled');
    if (el.checked || el.getAttribute('aria-checked') === 'true') bits.push('checked');
    if (el.getAttribute('aria-expanded') === 'true') bits.push('expanded');
    if (el.required) bits.push('required');
    if (el === document.activeElement) bits.push('focused');
    return bits.join(',');
  };
  const regionFor = (el) => {
    const host = el.closest('dialog,[role="dialog"],form,nav,[role="navigation"],header,footer,aside,main');
    if (!host) return 'other';
    const tag = host.tagName.toLowerCase();
    if (tag === 'dialog' || host.getAttribute('role') === 'dialog') return 'dialog';
    if (tag === 'nav' || host.getAttribute('role') === 'navigation') return 'nav';
    return tag;
  };
  const out = { url: location.href, title: clean(document.title), text: '', elements: [], total: 0, frames: [] };
  // Hosts of the visible frames from other sites: a page whose content is an
  // embedded challenge (DataDome) has no text or controls of its own.
  for (const f of document.querySelectorAll('iframe')) {
    let host = '';
    try { const u = new URL(f.src, location.href); if (/^https?:$/.test(u.protocol) && u.host !== location.host) host = u.host; } catch (e) {}
    if (host && visible(f) && !out.frames.includes(host) && out.frames.length < 5) out.frames.push(host);
  }
  const all = `

const browserDescribeResult = `;
  out.total = all.length;
  const cap = 1500;
  all.slice(0, cap).forEach((el, i) => {
    el.setAttribute('data-plori-el', String(i));
    let value = '';
    if ('value' in el && typeof el.value === 'string') {
      value = (roleFor(el) === 'input:password' && el.value) ? '(filled)' : clean(el.value);
    }
    out.elements.push({ i: i, role: roleFor(el), label: labelFor(el), value: value, state: stateFor(el), region: regionFor(el) });
  });
  // Each part is already collapsed, so leading whitespace cannot move a cut at 64 KiB
  // into the 2 KiB prefix kept by Go. Go redacts before its own bounds. One part per
  // line lets Go report which text an action added.
  out.text = pageParts.join('\n').slice(0, 65536);
  return JSON.stringify(out);
})()`

const BrowserScrollScript = "window.scrollBy(0, window.innerHeight); document.title"

const browserSettleJS = `(() => {
  try {
    if (window.__ploriBusy === undefined) {
      window.__ploriBusy = 0;
      const done = () => { window.__ploriBusy = Math.max(0, window.__ploriBusy - 1); };
      const f = window.fetch;
      if (typeof f === 'function') {
        window.fetch = function () {
          window.__ploriBusy++;
          let p;
          try { p = f.apply(this, arguments); } catch (e) { done(); throw e; }
          Promise.resolve(p).then(done, done);
          return p;
        };
      }
      const X = window.XMLHttpRequest && window.XMLHttpRequest.prototype;
      if (X && typeof X.send === 'function') {
        const send = X.send;
        X.send = function () {
          window.__ploriBusy++;
          this.addEventListener('loadend', done, { once: true });
          try { return send.apply(this, arguments); } catch (e) { done(); throw e; }
        };
      }
    }
  } catch (e) {}
  const SEL = 'a[href],button,input,select,textarea,summary,[role="button"],[role="link"],[role="checkbox"],[role="radio"],[role="switch"],[role="tab"],[role="menuitem"],[role="option"],[role="combobox"],[contenteditable="true"]';
  const shown = (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  let n = 0;
  for (const el of document.querySelectorAll(SEL)) if (shown(el)) n++;
  const text = document.body ? (document.body.innerText || '').length : 0;
  let combo = false, opts = 0;
  const target = %s;
  const el = target ? document.querySelector(target) : null;
  if (el) {
    const host = el.closest('[role="combobox"]');
    const ac = (el.getAttribute('aria-autocomplete') || '').toLowerCase();
    combo = !!host || ac === 'list' || ac === 'both';
    if (combo) {
      const ids = [el, host].filter(Boolean)
        .map((x) => x.getAttribute('aria-controls') || x.getAttribute('aria-owns') || '')
        .join(' ').split(/\s+/).filter(Boolean);
      const roots = ids.map((id) => document.getElementById(id)).filter(Boolean);
      for (const root of roots.length ? roots : [document])
        for (const o of root.querySelectorAll('[role="option"]')) if (shown(o)) opts++;
    }
  }
  return JSON.stringify({ ready: document.readyState, key: location.href + '|' + n + '|' + text,
    busy: window.__ploriBusy || 0, combo: combo, options: opts });
})()`

// SelectorFocused makes browser_download_info read the control that has the keyboard.
const SelectorFocused = ":focus"

// BrowserActionCheckPath answers whether an action needs the person's confirmation.
const BrowserActionCheckPath = "/v1/desktop/browser-action"

// BrowserPage is what browser_download_info reads about a control. Context is the visible text
// around it, without what a person typed.
type BrowserPage struct {
	URL     string         `json:"url"`
	Title   string         `json:"title"`
	Context string         `json:"context"`
	Control BrowserControl `json:"control"`
}

type BrowserControl struct {
	Role  string `json:"role"`
	Label string `json:"label"`
	Href  string `json:"href,omitempty"`
}

// BrowserActionCheck describes one action. Value is the chosen option or the pressed key.
type BrowserActionCheck struct {
	Action string      `json:"action"`
	Value  string      `json:"value,omitempty"`
	Page   BrowserPage `json:"page"`
}

type BrowserActionVerdict struct {
	Ask *bool `json:"ask"`
}

const browserDownloadJS = `(() => {
  const el = document.querySelector(%s);
  const a = el ? el.closest('a[href]') : null;
  return JSON.stringify({
    href: a ? a.href : '',
    download: a ? a.hasAttribute('download') : false,
    url: location.href,
    type: document.contentType || '',
    head: document.head ? document.head.childElementCount : 0,
    body: document.body ? document.body.childElementCount : 0,
    title: document.title || ''
  });
})()`

const browserControlJS = `(() => {
  const selector = %s, active = document.activeElement;
  const el = selector === ':focus' ? (active === document.body ? null : active) : document.querySelector(selector);
  const a = el ? el.closest('a[href]') : null;
  const clean = (s) => (s || '').replace(/\s+/g, ' ').trim();
  const name = (n) => clean(n.getAttribute('aria-label')) || clean((n.getAttribute('aria-labelledby') || '').split(/\s+/).map(id => (document.getElementById(id) || {}).textContent || '').join(' '));
  // Visible text and field names below root. What a person typed is left out.
  const read = (root, at) => {
    const parts = [];
    let length = 0, mark = -1, seen = 0;
    const add = (s) => { s = clean(s); if (s) { parts.push(s); length += s.length + 1; } };
    const walk = (n) => {
      if (length > 20000 || ++seen > 20000) return;
      if (n === at) mark = length;
      if (n.nodeType === 3) { add(n.nodeValue); return; }
      if (n.nodeType !== 1 || n.matches('script,style,noscript,template')) return;
      const contents = getComputedStyle(n).display === 'contents';
      if (!contents && !n.checkVisibility({checkOpacity: true, checkVisibilityCSS: true})) return;
      if (n.matches('input,textarea,select') || n.isContentEditable) {
        const type = n.type || 'text';
        add(['submit', 'button', 'reset'].includes(type) ? n.value || type : '[' + type + ' field' + (type === 'hidden' ? '' : ' ' + clean(name(n) || n.getAttribute('placeholder') || n.getAttribute('name'))) + ']');
        return;
      }
      if (n.tagName === 'IMG') { add(n.alt); return; }
      n.childNodes.forEach(walk);
    };
    walk(root);
    const text = parts.join(' '), start = Math.max(0, mark - 1100);
    return text.slice(start, start + 1500);
  };
  const target = el && (el.closest('a[href],button,[role="button"],[role="menuitem"],[role="option"],[role="tab"],summary') || el);
  let control = null, context = '';
  if (target) {
    const field = target.matches('input,textarea,select') || target.isContentEditable;
    const labels = [...(target.labels || [])].map(l => read(l, null)).join(' ');
    const label = name(target) || (field ? (['submit', 'button', 'reset'].includes(target.type) ? target.value || target.type : labels || target.getAttribute('placeholder')) : read(target, null)) || target.getAttribute('title') || target.getAttribute('name');
    const tag = target.tagName.toLowerCase();
    control = {role: target.getAttribute('role') || (tag === 'input' ? 'input:' + target.type : tag === 'a' ? 'link' : tag), label: clean(label).slice(0, 200), href: a ? (a.origin + a.pathname).slice(0, 300) : ''};
    const dialog = target.closest('dialog,[role="dialog"],[role="alertdialog"]');
    let host = dialog || target.closest('form') || target.parentElement || target;
    context = read(host, target);
    while (!dialog && context.length < 200 && host !== document.body && host.parentElement) {
      host = host.parentElement;
      context = read(host, target);
    }
  }
  return JSON.stringify({
    missing: !el,
    control: control,
    context: context,
    href: a ? a.href : '',
    download: a ? a.hasAttribute('download') : false,
    url: location.href,
    type: document.contentType || '',
    head: document.head ? document.head.childElementCount : 0,
    body: document.body ? document.body.childElementCount : 0,
    title: document.title || ''
  });
})()`

const browserExpandJS = `(() => {
 const details = (` + browserClosedDetails + `)(document.querySelector(%s));
 if (!details) throw new Error('Expected a closed disclosure');
 details.open = true;
 return 'Expanded';
})()`

// BrowserControlScript answers browser_download_info in Plori's browser on a computer: the
// download reading and the control it belongs to.
func BrowserControlScript(selector string) string {
	q, _ := json.Marshal(selector)
	return fmt.Sprintf(browserControlJS, q)
}

func BrowserTargetScript(operation, selector string) (string, error) {
	q, _ := json.Marshal(selector)
	switch operation {
	case ToolBrowserSettle:
		return fmt.Sprintf(browserSettleJS, q), nil
	case ToolBrowserDownloadInfo:
		return fmt.Sprintf(browserDownloadJS, q), nil
	case ToolBrowserExpand:
		return fmt.Sprintf(browserExpandJS, q), nil
	default:
		return "", fmt.Errorf("unknown browser operation %q", operation)
	}
}
