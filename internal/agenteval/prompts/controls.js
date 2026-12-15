// Run in the page. Expose the labels a user can discover, never HTML,
// script, selectors, local storage or hidden form fields.
(action => {
  const visibility = {opacityProperty: true, visibilityProperty: true};
  // A nonempty layout box can still be outside the part an ancestor
  // paints. Keep scrollable content available, but exclude clipped text.
  function rendered(el, rect) {
    if (!el.checkVisibility(visibility)) return false;
    let {left, right, top, bottom} = rect;
    if (right + scrollX <= 0 || bottom + scrollY <= 0) return false;
    for (let p = el; p; p = p.parentElement) {
      const css = getComputedStyle(p);
      const clipX = css.overflowX === 'hidden' || css.overflowX === 'clip';
      const clipY = css.overflowY === 'hidden' || css.overflowY === 'clip';
      if (!clipX && !clipY) continue;
      const box = p.getBoundingClientRect();
      if (clipX) {
        left = Math.max(left, box.left + p.clientLeft);
        right = Math.min(right, box.left + p.clientLeft + p.clientWidth);
      }
      if (clipY) {
        top = Math.max(top, box.top + p.clientTop);
        bottom = Math.min(bottom, box.top + p.clientTop + p.clientHeight);
      }
    }
    return right > left && bottom > top;
  }
  // innerText includes every option in a closed select. Read rendered text
  // nodes so a choice, a hidden answer or a typed value cannot be the result.
  function visibleText() {
    if (!document.body) return '';
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    let result = '', previous, previousBlock, node;
    while ((node = walker.nextNode()) && result.length < 64000) {
      const el = node.parentElement;
      if (!el || el.isContentEditable || el.closest('script,style,template,noscript,select,textarea')) continue;
      range.selectNodeContents(node);
      const box = range.getBoundingClientRect();
      if (!rendered(el, box)) continue;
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
    'button,input,textarea,select,a[href],summary,[contenteditable]:not([contenteditable=false i]),[role=button],[role=radio],[role=checkbox],[role=tab],[tabindex="0"]'
  )].filter(el => {
    if (el.matches('input[type="hidden"],input[type="file"],input[type="password"]')) return false;
    return rendered(el, el.getBoundingClientRect());
  }).slice(0, 80);
  function describe(el, index) {
    const label = el.getAttribute('aria-label') ||
      [...(el.labels || [])].filter(l => l.checkVisibility(visibility)).map(l => l.innerText).join(' ') ||
      (el.isContentEditable || el.matches('select') ? '' : el.innerText) || el.placeholder || el.title || '';
    const kind = el.isContentEditable ? 'editable' : el.getAttribute('role') || el.type || el.localName;
    return {
      id: index + 1, kind: String(kind).slice(0, 40), label: label.trim().slice(0, 120),
      value: (el.isContentEditable ? el.innerText : el.matches('select') ? el.selectedOptions[0]?.label || '' :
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
  if (action.op === 'fill' && (el.readOnly || (!el.isContentEditable && !el.matches('input,textarea'))))
    return {problem:'Control is not editable'};
  // Chromium's native date/time pickers don't accept pasted text. Set the
  // exposed form value and emit the same input/change events as a selection.
  const picker = action.op === 'fill' && el.matches('input:is([type=date],[type=datetime-local],[type=time],[type=month],[type=week],[type=range],[type=color])');
  if (picker || action.op === 'select') {
    const option = [...(el.options || [])].find(o => o.label.trim() === action.text);
    if (!picker && (!option || option.hidden || option.matches(':disabled'))) return {problem: 'Option is unavailable'};
    const value = picker ? action.text : option.value;
    if (picker) {
      const copy = el.cloneNode();
      copy.value = value;
      const {rangeUnderflow, rangeOverflow, stepMismatch} = copy.validity;
      if (copy.value !== value || rangeUnderflow || rangeOverflow || stepMismatch)
        return {problem: 'Invalid value for this field'};
    }
    el.focus();
    el.value = value;
    for (const type of ['input','change']) el.dispatchEvent(new Event(type, {bubbles:true}));
    return {handled:true};
  }
  return {x,y};
})
