// Runs in the page just before serialising. It writes state that lives only
// in memory back into the DOM, so the serialised HTML renders the same way.
(() => {
  // Rules added through the CSSOM (styled-components, Emotion and similar)
  // are not in the <style> element's text.
  for (const sheet of document.styleSheets) {
    const node = sheet.ownerNode;
    if (!(node instanceof HTMLStyleElement)) continue;
    try {
      if (node.textContent.trim() === "" && sheet.cssRules.length > 0) {
        node.textContent = Array.from(sheet.cssRules, (r) => r.cssText).join("\n");
      }
    } catch {
      // Cross-origin sheet; nothing to read.
    }
  }
  for (const sheet of document.adoptedStyleSheets ?? []) {
    try {
      const style = document.createElement("style");
      style.textContent = Array.from(sheet.cssRules, (r) => r.cssText).join("\n");
      document.head.append(style);
    } catch {
      // Ignore sheets we cannot read.
    }
  }

  // Pin each image to the candidate the browser actually chose.
  for (const img of document.images) {
    const lazy = img.dataset.src || img.dataset.lazySrc || img.dataset.original;
    const current = img.currentSrc || img.src;
    if (current && !current.startsWith("data:")) {
      img.setAttribute("src", current);
    } else if (lazy) {
      img.setAttribute("src", new URL(lazy, document.baseURI).href);
    }
    img.removeAttribute("srcset");
    img.removeAttribute("sizes");
    img.removeAttribute("loading");
  }
  for (const source of document.querySelectorAll("picture > source")) {
    source.remove();
  }

  // A canvas has no markup for its pixels; replace it with a picture of them.
  for (const canvas of document.querySelectorAll("canvas")) {
    try {
      const img = document.createElement("img");
      img.src = canvas.toDataURL("image/png");
      img.width = canvas.width;
      img.height = canvas.height;
      img.style.cssText = canvas.style.cssText;
      img.className = canvas.className;
      canvas.replaceWith(img);
    } catch {
      // Tainted canvas; leave it.
    }
  }

  const doctype = document.doctype ? `<!DOCTYPE ${document.doctype.name}>` : "";
  return {
    baseURI: document.baseURI,
    finalURL: location.href,
    title: document.title,
    html: doctype + document.documentElement.outerHTML,
    shadowRoots: Array.from(document.querySelectorAll("*")).filter((e) => e.shadowRoot).length,
  };
})()
