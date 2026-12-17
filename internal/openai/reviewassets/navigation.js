(() => {
  const article = document.querySelector('.record');
  if (!article) return;
  const blocked = target => target.closest('a, button, input, select, textarea, audio, details, [contenteditable], .quote');
  const selected = () => !window.getSelection().isCollapsed;
  const move = direction => {
    const link = article.querySelector(`a[data-direction="${direction}"]`);
    if (link) link.click();
  };
  document.addEventListener('keydown', event => {
    if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.repeat || blocked(event.target) || selected()) return;
    if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      const link = article.querySelector(`a[data-direction="${event.key === 'ArrowLeft' ? 'older' : 'newer'}"]`);
      if (link) { event.preventDefault(); link.click(); }
    }
  });
  let start = null;
  article.addEventListener('touchstart', event => {
    if (event.touches.length !== 1 || blocked(event.target) || selected()) { start = null; return; }
    const touch = event.touches[0];
    if (touch.clientX < 40 || touch.clientX > innerWidth - 40) return;
    start = {x: touch.clientX, y: touch.clientY};
  }, {passive: true});
  article.addEventListener('touchend', event => {
    if (!start || event.changedTouches.length !== 1 || selected()) { start = null; return; }
    const dx = event.changedTouches[0].clientX - start.x;
    const dy = event.changedTouches[0].clientY - start.y;
    start = null;
    if (Math.abs(dx) > 90 && Math.abs(dx) > Math.abs(dy) * 2) move(dx > 0 ? 'older' : 'newer');
  }, {passive: true});
  article.addEventListener('touchcancel', () => { start = null; }, {passive: true});
})();
