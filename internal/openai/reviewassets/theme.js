(() => {
  const select = document.getElementById('theme');
  try {
    const saved = localStorage.getItem('voice-theme');
    if (['system', 'light', 'dark'].includes(saved)) select.value = saved;
    if (select.value !== 'system') document.documentElement.dataset.theme = select.value;
  } catch (_) { /* The system preference remains usable without storage. */ }
  select.addEventListener('change', () => {
    if (select.value === 'system') delete document.documentElement.dataset.theme;
    else document.documentElement.dataset.theme = select.value;
    try { localStorage.setItem('voice-theme', select.value); } catch (_) { /* Storage is optional. */ }
  });
})();
