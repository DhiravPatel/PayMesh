/**
 * Styles are installed through the CSSOM (constructable stylesheet or insertRule on an empty
 * <style> element), or as a <link> when the merchant passes `stylesheetUrl`. Neither requires
 * `style-src 'unsafe-inline'`: CSP restricts inline style *text* and style attributes, not CSSOM
 * rule insertion. Colour is never the only signal: states also carry text and icons.
 */

const RULES = [
  ".pm-checkout{font:15px/1.45 system-ui,-apple-system,'Segoe UI',Roboto,'Noto Sans','Noto Sans Devanagari',sans-serif;color:#1b1f24;max-width:460px;box-sizing:border-box}",
  ".pm-checkout *,.pm-checkout *::before,.pm-checkout *::after{box-sizing:inherit}",
  ".pm-amount{display:flex;justify-content:space-between;align-items:baseline;margin:0 0 12px;font-weight:600}",
  ".pm-amount strong{font-size:20px}",
  ".pm-fieldset{border:1px solid #c9ced6;border-radius:8px;margin:0 0 12px;padding:8px 12px}",
  ".pm-fieldset legend{font-weight:600;padding:0 4px}",
  ".pm-option{display:flex;align-items:center;gap:8px;padding:8px 4px;border-bottom:1px solid #eceef1}",
  ".pm-option:last-child{border-bottom:0}",
  ".pm-option input{width:18px;height:18px;margin:0}",
  ".pm-option label{flex:1;cursor:pointer}",
  ".pm-checkout [hidden]{display:none}", // also inside the flex fields below
  ".pm-field{display:flex;flex-direction:column;gap:4px;margin:0 0 12px}",
  ".pm-field label{font-weight:600}",
  ".pm-input,.pm-select{font:inherit;padding:10px;border:1px solid #8a929c;border-radius:6px;background:#fff;color:inherit}",
  ".pm-btn{font:inherit;font-weight:600;display:inline-flex;justify-content:center;align-items:center;gap:6px;min-height:44px;padding:10px 16px;border-radius:6px;border:2px solid var(--pm-primary,#0b57d0);background:var(--pm-primary,#0b57d0);color:#fff;cursor:pointer;text-decoration:none}",
  ".pm-btn[disabled]{opacity:.55;cursor:not-allowed}",
  ".pm-btn-secondary{background:#fff;color:var(--pm-primary,#0b57d0)}",
  ".pm-btn-block{width:100%}",
  ".pm-btn:focus-visible,.pm-input:focus-visible,.pm-select:focus-visible,.pm-option input:focus-visible{outline:3px solid #f2a900;outline-offset:2px}",
  ".pm-actions{display:flex;flex-wrap:wrap;gap:8px;margin:12px 0}",
  ".pm-help{margin:8px 0;color:#3c434d}",
  ".pm-error{color:#a50e0e;font-weight:600;margin:8px 0}",
  ".pm-error::before{content:'\\26A0\\FE0E  '}",
  ".pm-success{color:#0b6b2b;font-weight:600}",
  ".pm-success::before{content:'\\2713  '}",
  ".pm-failure{color:#a50e0e;font-weight:600}",
  ".pm-failure::before{content:'\\2715  '}",
  ".pm-qr{width:240px;height:240px;max-width:100%;display:block;margin:8px auto}",
  ".pm-timer{font-variant-numeric:tabular-nums;text-align:center;margin:4px 0}",
  ".pm-dl{display:grid;grid-template-columns:auto 1fr auto;gap:6px 10px;align-items:center;margin:8px 0}",
  ".pm-dl dt{font-weight:600}",
  ".pm-dl dd{margin:0;font-family:ui-monospace,Menlo,Consolas,monospace;word-break:break-all}",
  ".pm-handoff{min-height:120px;margin:8px 0}",
  ".pm-sr{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}",
  ".pm-heading{font-size:17px;margin:4px 0 8px}",
];

const MARK = "data-paymesh-checkout-styles";

export function installStyles(doc: Document, stylesheetUrl?: string): void {
  if (doc.querySelector(`[${MARK}]`) || (doc as DocWithFlag).__paymeshStyles) return;
  if (stylesheetUrl) {
    const link = doc.createElement("link");
    link.rel = "stylesheet";
    link.href = stylesheetUrl;
    link.setAttribute(MARK, "");
    doc.head.appendChild(link);
    return;
  }
  const Ctor = (doc.defaultView as (Window & typeof globalThis) | null)?.CSSStyleSheet;
  const adoptable = doc as Document & { adoptedStyleSheets?: CSSStyleSheet[] };
  if (Ctor && Array.isArray(adoptable.adoptedStyleSheets) && "replaceSync" in Ctor.prototype) {
    try {
      const sheet = new Ctor();
      RULES.forEach((r) => insert(sheet, r));
      adoptable.adoptedStyleSheets = [...adoptable.adoptedStyleSheets, sheet];
      (doc as DocWithFlag).__paymeshStyles = true;
      return;
    } catch {
      /* fall through to <style> + insertRule */
    }
  }
  const style = doc.createElement("style");
  style.setAttribute(MARK, "");
  doc.head.appendChild(style); // empty element: no inline CSS text is ever parsed
  const sheet = style.sheet;
  if (sheet) RULES.forEach((r) => insert(sheet, r));
}

type DocWithFlag = Document & { __paymeshStyles?: boolean };

function insert(sheet: CSSStyleSheet, rule: string): void {
  try {
    sheet.insertRule(rule, sheet.cssRules.length);
  } catch {
    /* ignore rules an old browser cannot parse */
  }
}
