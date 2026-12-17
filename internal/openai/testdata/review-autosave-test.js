// Synthetic browser test for the production editor. No requests leave the page.
const reviewResults = [];
const originalMarkup = document.querySelector('.record').outerHTML;
let revisionNumber = 0, replyToReplay, replay = false, hold = false, release, serverText = 'synthetic original';
const requestIDs = [];
const waits = ms => new Promise(resolve => setTimeout(resolve, ms));
const verify = (ok, name) => reviewResults.push((ok ? 'PASS ' : 'FAIL ') + name);
window.fetch = async (_path, options) => {
  if (options?.method !== 'POST') throw new Error('unexpected read');
  requestIDs.push(options.headers['X-Review-Request']);
  if (hold) await new Promise(resolve => { release = resolve; });
  if (replay) { replay = false; return new Response(JSON.stringify(replyToReplay), {status: 200}); }
  const body = new URLSearchParams(options.body);
  serverText = body.get('correctText') || serverText;
  const newRevision = 'revision-' + (++revisionNumber);
  const container = document.createElement('div'); container.innerHTML = originalMarkup;
  container.querySelectorAll('input[name=revision]').forEach(input => { input.value = newRevision; input.setAttribute('value', newRevision); });
  container.querySelector('textarea').textContent = body.get('correctText') || 'synthetic original';
  const response = {id: '20261125T153000Z-00000000', revision: newRevision, submittedRevision: body.get('revision'), requestId: options.headers['X-Review-Request'], html: container.innerHTML};
  replyToReplay = response;
  return new Response(JSON.stringify(response), {status: 200});
};
async function runReviewAutosaveTests() {
  const text = document.querySelector('[data-autosave] textarea');
  const status = () => document.querySelector('.save-status').textContent;
  const change = value => { text.value = value; text.dispatchEvent(new Event('input', {bubbles: true})); };
  try {
    text.dispatchEvent(new CompositionEvent('compositionstart', {bubbles: true}));
    change('composition draft'); await waits(1000);
    verify(revisionNumber === 0, 'composition must not save');
    text.dispatchEvent(new CompositionEvent('compositionend', {bubbles: true}));
    await waits(400); verify(revisionNumber === 0, 'idle delay must not save early');
    await waits(550); verify(revisionNumber === 1, 'idle edit saves');
    hold = true; change('focus draft'); await waits(900);
    const summary = [...document.querySelectorAll('summary')].find(el => el.textContent === 'Release');
    summary.parentElement.open = true; summary.focus(); hold = false; release(); await waits(50);
    const currentSummary = [...document.querySelectorAll('summary')].find(el => el.textContent === 'Release');
    verify(currentSummary.parentElement.open && document.activeElement === currentSummary, 'release stays open and focused');
    replay = true; hold = true; change('new unsaved draft'); await waits(900);
    const link = document.querySelector('.review-nav a');
    const navigation = new MouseEvent('click', {bubbles: true, cancelable: true});
    link.dispatchEvent(navigation);
    verify(navigation.defaultPrevented, 'navigation waits for pending save');
    hold = false; release(); await waits(50);
    verify(!status().includes('Saved.') && text.value === 'new unsaved draft' && serverText === 'focus draft', 'stale response preserves unsaved draft');
    verify(status().includes('Retry'), 'stale response offers retry');
    [...document.querySelectorAll('.save-status button')].find(el => el.textContent === 'Retry').click();
    await waits(50);
    verify(status().includes('Saved.') && requestIDs.at(-1) && requestIDs.at(-1) !== requestIDs.at(-2), 'retry uses a new request identity');
  } catch (error) { reviewResults.push('ERROR ' + error.message); }
  document.querySelector('#result').textContent = reviewResults.join('\n');
}
