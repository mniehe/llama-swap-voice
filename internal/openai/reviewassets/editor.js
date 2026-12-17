(() => {
  const article = document.querySelector('.record');
  const editor = article?.querySelector('form[data-autosave]');
  if (!editor) return;
  const text = editor.querySelector('textarea');
  const editorPath = editor.getAttribute('action');
  const id = new URL(editorPath, location.href).pathname.split('/').pop();
  let revision = editor.elements.revision.value;
  let saved = text.value;
  let composing = false, timer = null, running = null, blocked = false, leaving = false;
  let undo = null, failure = null, chain = Promise.resolve(), lastChange = 0;
  function enqueue(work) {
    const task = chain.then(work);
    chain = task.catch(() => false);
    running = task;
    task.finally(() => { if (running === task) running = null; });
    return task;
  }
  const status = document.createElement('section');
  status.setAttribute('aria-live', 'polite');
  status.className = 'save-status';
  article.prepend(status);
  editor.querySelector('button[value=correct]').hidden = true;
  const dirty = () => text.value !== saved;
  const speakerDirty = () => [...article.querySelectorAll('.assignment textarea')].some(t => t.value !== t.defaultValue);
  const valid = value => value.trim() !== '' && new TextEncoder().encode(value.replace(/\r\n?/g, '\n')).length <= 16384;
  const button = (label, action) => {
    const b = document.createElement('button');
    b.type = 'button'; b.textContent = label; b.addEventListener('click', action); status.append(' ', b);
  };
  const message = value => { status.replaceChildren(document.createTextNode(value)); };
  function showSaved() {
    message(dirty() ? 'Changes waiting to save.' : 'Saved.');
    if (undo) button('Undo ' + (undo.keep === 'true' ? 'release' : 'keep'), async () => {
      if (undo.keep === 'false' && !confirm('Release preserves annotations, but the recording may expire after seven days or be removed under storage pressure. Older recordings may disappear at the next cleanup. Release it?')) return;
      const action = undo; undo = null;
      await enqueue(async () => {
        if (await flushCore() && revision === action.revision) {
          await send(action.path, new URLSearchParams({keep: action.keep}), false);
          undo = null;
          if (!blocked) showSaved();
        }
      });
    });
  }
  // Keep the audio and correction form in the document throughout an update.
  function apply(html, preserveText) {
    const incoming = new DOMParser().parseFromString(html, 'text/html').querySelector('.record');
    if (!incoming) throw new Error('Invalid response');
    const nextEditor = incoming.querySelector('form[data-autosave]');
    if (!nextEditor) throw new Error('Invalid response');
    const nextText = nextEditor.querySelector('textarea').value;
    const active = document.activeElement;
    const openDetails = [...article.querySelectorAll('details[open]')].map(details => details.querySelector(':scope > summary')?.textContent);
    const focusedSummary = active?.matches('summary') && article.contains(active) ? active.textContent : null;
    const focusKey = active?.matches('button') && article.contains(active) ? [active.closest('form')?.getAttribute('action'), active.name, active.value, active.textContent] : null;
    const oldChoices = article.querySelector('.choices');
    const nextChoices = incoming.querySelector('.choices');
    const oldDetails = editor.closest('details');
    const nextDetails = nextEditor.closest('details');
    for (const child of [...oldChoices.children]) if (child !== oldDetails) child.remove();
    for (const child of [...nextChoices.children]) if (child !== nextDetails) oldChoices.append(child);
    const assignment = article.querySelector('.assignment');
    const preserveAssignment = assignment && [...assignment.querySelectorAll('textarea')].some(t => t === active || t.value !== t.defaultValue);
    const keep = new Set([status, article.querySelector('audio'), article.querySelector('.review-nav'), oldChoices]);
    if (preserveAssignment) keep.add(assignment);
    const fresh = [...incoming.children].filter(el => !el.matches('audio, .review-nav, .choices') && !(preserveAssignment && el.matches('.assignment')));
    for (const el of [...article.children]) if (!keep.has(el)) el.remove();
    // Insert each new section around the stable audio and editor.
    const audio = article.querySelector('audio');
    let after = audio;
    for (const el of fresh) {
      if (el.matches('h1, .details')) article.insertBefore(el, audio);
      else if (el.matches('.assignment') || el.querySelector('button[value="mark-nonspeech"], button[value="clear-nonspeech"]')) article.append(el);
      else { after.after(el); after = el; }
    }
    if (!preserveText) text.value = nextText;
    editor.querySelector('button[value=correct]').hidden = true;
    for (const field of article.querySelectorAll('input[name=revision]')) field.value = revision;
    for (const details of article.querySelectorAll('details')) {
      const summary = details.querySelector(':scope > summary');
      if (openDetails.includes(summary?.textContent)) details.open = true;
      if (focusedSummary && summary?.textContent === focusedSummary && !active.isConnected) summary.focus();
    }
    if (focusKey && !active.isConnected) {
      const match = [...article.querySelectorAll('button')].find(b => b.closest('form')?.getAttribute('action') === focusKey[0] && b.name === focusKey[1] && b.value === focusKey[2] && b.textContent === focusKey[3]);
      match?.focus();
    }
  }
  function fail(messageText, action) {
    blocked = true; failure = action;
    message(messageText);
    button('Retry', async () => { blocked = false; failure = null; if (action) await enqueue(action); else await flush(); });
    button('Discard local changes', () => { if (confirm('Discard unsaved changes and reload this recording?')) { leaving = true; location.reload(); } });
  }
  async function conflict() {
    blocked = true; undo = null;
    message('This recording changed elsewhere. Loading the latest version…');
    try {
      const response = await fetch('/recordings/' + id, {cache: 'no-store'});
      if (response.status === 404) { fail('This recording expired. Copy your text before leaving.', null); return; }
      if (!response.ok) throw new Error('load failed');
      const html = await response.text();
      const page = new DOMParser().parseFromString(html, 'text/html');
      const form = page.querySelector('form[data-autosave]');
      if (!form) throw new Error('invalid page');
      const latestRevision = form.elements.revision.value;
      const latestText = form.querySelector('textarea').value;
      message('Another edit was saved. Compare the latest text with your draft below, then choose.');
      const label = document.createElement('label'); label.textContent = 'Latest text';
      const latest = document.createElement('textarea'); latest.readOnly = true; latest.value = latestText; label.append(latest); status.append(label);
      if (dirty()) button('Use my draft', async () => { revision = latestRevision; saved = latestText; blocked = false; apply(html, true); await flush(); });
      button('Use latest', () => { revision = latestRevision; saved = latestText; blocked = false; apply(html, false); showSaved(); });
    } catch (_) { fail('Could not load the latest version. Your draft is still here.', conflict); }
  }
  async function send(path, fields, correction) {
    const submitted = revision;
    const requestID = Array.from(crypto.getRandomValues(new Uint8Array(16)), byte => byte.toString(16).padStart(2, '0')).join('');
    fields.set('revision', submitted);
    const submittedText = correction ? fields.get('correctText') : null;
    message('Saving…');
    try {
      const response = await fetch(path, {method: 'POST', headers: {'Content-Type': 'application/x-www-form-urlencoded', 'X-Review-Response': 'json', 'X-Review-Request': requestID}, body: fields, cache: 'no-store'});
      if (response.status === 409) { await conflict(); return false; }
      if (response.status === 404) { fail('This recording expired. Copy your text before leaving.', null); return false; }
      if (!response.ok) throw new Error('save failed');
      const result = await response.json();
      if (result.id !== id || revision !== submitted || result.submittedRevision !== submitted || result.requestId !== requestID || !result.revision || !result.html) throw new Error('invalid response');
      revision = result.revision;
      if (correction) saved = submittedText;
      if (fields.get('action') === 'add-speaker' && fields.get('verdict') === 'correct') {
        for (const form of article.querySelectorAll('.assignment form')) {
          const input = form.querySelector('textarea');
          if (form.elements.profile?.value === fields.get('profile') && input?.value === fields.get('correctText')) input.defaultValue = input.value;
        }
      }
      const changed = dirty();
      apply(result.html, changed || correction);
      if (!correction && !changed) saved = text.value;
      if (path.endsWith('/keep')) undo = {path, revision, keep: fields.get('keep') === 'true' ? 'false' : 'true'};
      else undo = null;
      showSaved();
      if (correction && dirty()) schedule();
      return true;
    } catch (_) {
      const retry = async () => {
        if (!correction && !await flushCore()) return false;
        return send(path, fields, correction);
      };
      fail('Could not save. Your changes are still here.', retry);
      return false;
    }
  }
  async function flushCore(immediate = true) {
    clearTimeout(timer);
    if (blocked || composing) return false;
    if (!immediate && performance.now() - lastChange < 850) { schedule(); return true; }
    while (dirty()) {
      const value = text.value;
      if (!valid(value)) { fail('Enter a non-empty correction of at most 16384 bytes.', null); return false; }
      const fields = new URLSearchParams({action: 'correct', correctText: value});
      const ok = await send(editorPath, fields, true);
      if (!ok || blocked || composing) return false;
      if (!immediate && dirty()) { schedule(); return true; }
    }
    return true;
  }
  function flush() { return enqueue(flushCore); }
  function schedule() {
    clearTimeout(timer);
    if (blocked || composing) return;
    if (dirty()) { message('Changes waiting to save.'); timer = setTimeout(() => enqueue(() => flushCore(false)), Math.max(0, 850 - (performance.now() - lastChange))); }
    else showSaved();
  }
  text.addEventListener('compositionstart', () => { composing = true; clearTimeout(timer); });
  text.addEventListener('compositionend', () => { composing = false; lastChange = performance.now(); schedule(); });
  text.addEventListener('input', () => { lastChange = performance.now(); schedule(); });
  document.addEventListener('submit', async event => {
    const form = event.target;
    if (!article.contains(form)) return;
    event.preventDefault();
    if (form === editor) { await flush(); return; }
    const fields = new URLSearchParams(new FormData(form));
    if (event.submitter?.name) fields.set(event.submitter.name, event.submitter.value);
    await enqueue(async () => { if (await flushCore()) await send(form.getAttribute('action'), fields, false); });
  });
  document.addEventListener('click', async event => {
    const link = event.target.closest('a[href]');
    if (!link || event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || link.target || link.origin !== location.origin || !link.pathname.startsWith('/recordings')) return;
    event.preventDefault();
    if (speakerDirty() && !confirm('Discard the unsubmitted speaker correction?')) return;
    if (await flush()) { leaving = true; location.href = link.href; }
  });
  window.addEventListener('beforeunload', event => {
    if (!leaving && (dirty() || speakerDirty() || running || blocked || composing || failure)) { event.preventDefault(); event.returnValue = ''; }
  });
})();
