// Run in the page. Expose the labels a user can discover, never HTML,
// script, selectors, local storage or hidden form fields.
(action => {
  const visibility = {opacityProperty: true, visibilityProperty: true};
  // Track the region reachable by scrolling. A fixed element stops
  // inheriting scroll offsets from its ancestors.
  function paintBounds(el) {
    if (!el.checkVisibility(visibility)) return null;
    let left = -Infinity, top = -Infinity, right = Infinity, bottom = Infinity;
    let up = 0, down = 0, back = 0, forward = 0;
    const shapes = [];
    for (let p = el; p; p = p.parentElement) {
      const css = getComputedStyle(p);
      const box = p.getBoundingClientRect();
      const clipX = css.overflowX === 'hidden' || css.overflowX === 'clip';
      const clipY = css.overflowY === 'hidden' || css.overflowY === 'clip';
      if (clipX) {
        left = Math.max(left, box.left + p.clientLeft - back);
        right = Math.min(right, box.left + p.clientLeft + p.clientWidth + forward);
      }
      if (clipY) {
        top = Math.max(top, box.top + p.clientTop - up);
        bottom = Math.min(bottom, box.top + p.clientTop + p.clientHeight + down);
      }
      if (css.clipPath !== 'none' || css.clip !== 'auto') shapes.push(p);
      if (p === document.scrollingElement || css.overflowX === 'auto' || css.overflowX === 'scroll') {
        back += p.scrollLeft;
        forward += Math.max(0, p.scrollWidth - p.clientWidth - p.scrollLeft);
      }
      if (p === document.scrollingElement || css.overflowY === 'auto' || css.overflowY === 'scroll') {
        up += p.scrollTop;
        down += Math.max(0, p.scrollHeight - p.clientHeight - p.scrollTop);
      }
      if (css.position === 'fixed') break;
    }
    left = Math.max(left, -back);
    top = Math.max(top, -up);
    right = Math.min(right, innerWidth + forward);
    bottom = Math.min(bottom, innerHeight + down);
    return right > left && bottom > top ? {left, right, top, bottom, shapes} : null;
  }
  function intersects(box, bounds) {
    return bounds && box.width > 0 && box.height > 0 && box.right > bounds.left &&
      box.bottom > bounds.top && box.left < bounds.right && box.top < bounds.bottom;
  }

  // Hit-test individual glyphs for non-rectangular clips. Chromium
  // applies both clip-path and legacy clip:rect() during hit testing.
  function paintedCenter(box, bounds) {
    const x = (box.left + box.right) / 2, y = (box.top + box.bottom) / 2;
    if (x < bounds.left || x >= bounds.right || y < bounds.top || y >= bounds.bottom) return false;
    if (!bounds.shapes.length) return true;
    const hits = document.elementsFromPoint(x, y);
    return bounds.shapes.every(p => hits.some(hit => p.contains(hit)));
  }

  // Most nodes fit in a single range. Split only partially clipped ranges
  // so the visible prefix cannot expose an answer hidden in the suffix.
  function fragment(node, range, box, bounds, start, end) {
    if (!intersects(box, bounds)) return '';
    if (!bounds.shapes.length && box.left >= bounds.left && box.right <= bounds.right &&
        box.top >= bounds.top && box.bottom <= bounds.bottom) return node.data.slice(start, end);
    if (end - start <= 1) {
      return paintedCenter(box, bounds) ? node.data.slice(start, end) : '';
    }
    const mid = Math.floor((start + end) / 2);
    range.setStart(node, start);
    range.setEnd(node, mid);
    const a = fragment(node, range, range.getBoundingClientRect(), bounds, start, mid);
    range.setStart(node, mid);
    range.setEnd(node, end);
    return a + fragment(node, range, range.getBoundingClientRect(), bounds, mid, end);
  }

  function visibleText(root, limit, editing = false) {
    if (!root) return {text: ''};
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const range = document.createRange();
    let result = '', previous, previousBlock, node;
    while (result.length <= limit && (node = walker.nextNode())) {
      const el = node.parentElement;
      if (!el || (!editing && el.isContentEditable) || el.closest('script,style,template,noscript,select,textarea')) continue;
      range.selectNodeContents(node);
      const box = range.getBoundingClientRect();
      const text = fragment(node, range, box, paintBounds(el), 0, node.length);
      if (!text) continue;
      let block = el;
      while (block.parentElement && getComputedStyle(block).display === 'inline') block = block.parentElement;
      if (previous && (block !== previousBlock || box.top >= previous.bottom || box.bottom <= previous.top)) result += '\n';
      else if (previous && box.left > previous.right + 2) result += ' ';
      const pre = getComputedStyle(el).whiteSpace.startsWith('pre');
      result += pre ? text : text.replace(/\s+/g, ' ');
      previous = box;
      previousBlock = block;
    }
    return {
      text: result.slice(0, limit).split('\n').map(s => s.trim()).join('\n').trim(),
      text_truncated: result.length > limit
    };
  }

  function available(option) {
    if (!option || option.matches(':disabled')) return false;
    for (let p = option; p && p.localName !== 'select'; p = p.parentElement) {
      const css = getComputedStyle(p);
      if (p.hidden || css.display === 'none' || css.visibility !== 'visible') return false;
    }
    return true;
  }
  function options(el) {
    return [...(el.options || [])].filter(available).slice(0, 24);
  }
  const fields = [...document.querySelectorAll(
    'button,input,textarea,select,a[href],summary,[contenteditable]:not([contenteditable=false i]),[role=button],[role=radio],[role=checkbox],[role=tab],[tabindex="0"]'
  )].filter(el => {
    if (el.matches('input[type="hidden"],input[type="file"],input[type="password"]')) return false;
    const box = el.getBoundingClientRect(), bounds = paintBounds(el);
    return intersects(box, bounds) && (!bounds.shapes.length || paintedCenter(box, bounds));
  }).slice(0, 80);
  function describe(el, index) {
    const label = el.getAttribute('aria-label') ||
      [...(el.labels || [])].map(l => visibleText(l, 120).text).join(' ') ||
      (el.isContentEditable || el.matches('select') ? '' : visibleText(el, 120).text) || el.placeholder || el.title || '';
    const kind = el.isContentEditable ? 'editable' : el.getAttribute('role') || el.type || el.localName;
    return {
      id: index + 1, kind: String(kind).slice(0, 40), label: label.trim().slice(0, 120),
      value: (el.isContentEditable ? visibleText(el, 128, true).text : el.matches('select') ?
        (available(el.selectedOptions[0]) ? el.selectedOptions[0].label : '') :
        el.matches('input:not([type=checkbox],[type=radio]),textarea') ? el.value : '').slice(0, 128),
      disabled: el.matches(':disabled,[aria-disabled="true"]'),
      checked: el.matches('input[type=checkbox],input[type=radio]') ? el.checked : undefined,
      options: el.options ? options(el).map(o => o.label.slice(0, 60)) : undefined
    };
  }
  if (!action) {
    return {
      ...visibleText(document.body, 64000),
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
    const option = options(el).find(o => o.label.trim() === action.text);
    if (!picker && !option) return {problem: 'Option is unavailable'};
    const value = picker ? action.text : option.value;
    if (picker) {
      const copy = el.cloneNode();
      copy.value = value;
      const {rangeUnderflow, rangeOverflow, stepMismatch} = copy.validity;
      if (copy.value !== value || rangeUnderflow || rangeOverflow || stepMismatch)
        return {problem: 'Invalid value for this field'};
    }
    el.focus();
    if (picker ? el.value === value : el.selectedIndex === option.index) return {handled:true};
    if (picker) el.value = value;
    else el.selectedIndex = option.index;
    for (const type of ['input','change']) el.dispatchEvent(new Event(type, {bubbles:true}));
    return {handled:true};
  }
  return {x,y};
})
