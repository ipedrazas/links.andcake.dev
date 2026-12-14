// Measures a rendered page. Used on the live page and on its snapshot so the
// two can be compared.
(() => {
  const images = Array.from(document.images).filter((i) => i.getAttribute("src") || i.currentSrc);
  const fonts = Array.from(document.fonts);
  let handlers = 0;
  for (const el of document.querySelectorAll("*")) {
    for (const attr of el.attributes) {
      if (attr.name.startsWith("on")) handlers++;
    }
  }
  return {
    images: images.length,
    brokenImages: images.filter((i) => i.complete && i.naturalWidth === 0).length,
    fontsLoaded: fonts.filter((f) => f.status === "loaded").length,
    fontsFailed: fonts.filter((f) => f.status === "error").length,
    scripts: document.scripts.length,
    handlers,
    frames: document.querySelectorAll("iframe, frame, object, embed").length,
    height: Math.max(document.documentElement.scrollHeight, document.body ? document.body.scrollHeight : 0),
    text: document.body ? document.body.innerText : "",
  };
})()
