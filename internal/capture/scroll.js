// Scrolls down the page in steps so lazy-loaded content starts loading, then
// returns to the top.
(async () => {
  const step = Math.max(400, window.innerHeight);
  const deadline = Date.now() + 8000;
  const pageHeight = () => Math.max(document.documentElement.scrollHeight, document.body ? document.body.scrollHeight : 0);
  let y = 0;
  while (Date.now() < deadline) {
    y += step;
    window.scrollTo(0, y);
    await new Promise((r) => setTimeout(r, 120));
    if (y >= pageHeight() - window.innerHeight) break;
  }
  window.scrollTo(0, 0);
  await new Promise((r) => setTimeout(r, 200));
  return true;
})()
