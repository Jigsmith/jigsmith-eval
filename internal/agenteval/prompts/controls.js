// Run in the page. Expose the labels a user can discover, never HTML,
// script, selectors, local storage or hidden form fields.
(action => {
  const visibility = {opacityProperty: true, visibilityProperty: true};
  // innerText includes every option in a closed select. Read rendered text
  // nodes so a choice, a hidden answer or a typed value cannot be the result.
  function visibleText() {
    if (!document.body) return '';
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    let result = '', previous, previousBlock, node;
    while ((node = walker.nextNode()) && result.length < 64000) {
      const el = node.parentElement;
      if (!el || el.closest('script,style,template,noscript,select,textarea,[contenteditable=true]')) continue;
      if (!el.checkVisibility(visibility)) continue;
      range.selectNodeContents(node);
      const box = range.getBoundingClientRect();
      if (!box.width || !box.height || box.right + scrollX <= 0 || box.bottom + scrollY <= 0) continue;
      let block = el;
      while (block.parentElement && getComputedStyle(block).display === 'inline') block = block.parentElement;
      if (previous && (block !== previousBlock || box.top >= previous.bottom || box.bottom <= previous.top)) result += '\n';
      else if (previous && box.left > previous.right + 2) result += ' ';
      const pre = getComputedStyle(el).whiteSpace.startsWith('pre');
      result += pre ? node.data : node.data.replace(/\s+/g, ' ');
      previous = box;
      previousBlock = block;
    }
    return result.slice(0, 64000).split('\n').map(s => s.trim()).join('\n').trim();
  }
  const fields = [...document.querySelectorAll(
    'button,input,textarea,select,a[href],summary,[contenteditable=true],[role=button],[role=radio],[role=checkbox],[role=tab],[tabindex="0"]'
  )].filter(el => {
    if (el.matches('input[type="hidden"],input[type="file"],input[type="password"]')) return false;
    const rect = el.getBoundingClientRect();
    return rect.width > 0 && rect.height > 0 &&
      el.checkVisibility(visibility);
  }).slice(0, 80);
  function describe(el, index) {
    const label = el.getAttribute('aria-label') ||
      [...(el.labels || [])].filter(l => l.checkVisibility(visibility)).map(l => l.innerText).join(' ') ||
      (el.matches('select') ? '' : el.innerText) || el.placeholder || el.title || '';
    const kind = el.getAttribute('role') || el.type || el.localName;
    return {
      id: index + 1, kind: String(kind).slice(0, 40), label: label.trim().slice(0, 120),
      value: (el.matches('select') ? el.selectedOptions[0]?.label || '' :
        el.matches('input:not([type=checkbox],[type=radio]),textarea') ? el.value : '').slice(0, 128),
      disabled: el.matches(':disabled,[aria-disabled="true"]'),
      checked: el.matches('input[type=checkbox],input[type=radio]') ? el.checked : undefined,
      options: el.options ? [...el.options].filter(o => !o.hidden).slice(0, 24).map(o => o.label.slice(0, 60)) : undefined
    };
  }
  if (!action) {
    return {
      text: visibleText(),
      controls: fields.map(describe), width: innerWidth, height: innerHeight, scroll: Math.round(scrollY)
    };
  }
  const el = fields[action.id - 1];
  if (!el) return {problem: 'Control is no longer available'};
  const info = describe(el, action.id - 1);
  if (info.kind !== action.kind || info.label !== action.label)
    return {problem: 'Controls changed. Inspect the new screen.'};
  if (info.disabled) return {problem: 'Control is disabled'};
  el.scrollIntoView({block: 'center', inline: 'nearest', behavior: 'instant'});
  const rect = el.getBoundingClientRect();
  const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2;
  if (!el.contains(document.elementFromPoint(x,y))) return {problem: 'Control is covered'};
  if (action.op === 'fill' && (el.readOnly || !el.matches('input,textarea,[contenteditable=true]')))
    return {problem:'Control is not editable'};
  // Chromium's native date/time pickers don't accept pasted text. Set the
  // exposed form value and emit the same input/change events as a selection.
  const picker = action.op === 'fill' && el.matches('input:is([type=date],[type=datetime-local],[type=time],[type=month],[type=week],[type=range],[type=color])');
  if (picker || action.op === 'select') {
    const option = [...(el.options || [])].find(o => o.label.trim() === action.text);
    if (!picker && (!option || option.hidden || option.matches(':disabled'))) return {problem: 'Option is unavailable'};
    el.focus();
    const value = picker ? action.text : option.value;
    const copy = el.cloneNode();
    if (picker) {
      copy.value = value;
      if (copy.value !== value) return {problem: 'Invalid value for this field'};
    }
    el.value = value;
    for (const type of ['input','change']) el.dispatchEvent(new Event(type, {bubbles:true}));
    return {handled:true};
  }
  return {x,y};
})
