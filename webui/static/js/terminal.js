// VT100/xterm-compatible terminal emulator used by the VM console.
//
// Screen is a pure model (no DOM) so it can be tested in isolation. It keeps a
// cell grid with a cursor and implements the control functions guest shells
// rely on: carriage return, backspace, tabs, cursor movement, erase in
// line/display (which is how readline removes deleted characters), insert and
// delete characters/lines, scroll regions, the alternate screen, DEC line
// drawing and SGR colours. It answers the colour queries (OSC 4, 10, 11 and
// 12) that agent TUIs send to pick a theme. Terminal renders a Screen into the
// DOM.

const BOLD = 1, DIM = 2, ITALIC = 4, UNDERLINE = 8, BLINK = 16, INVERSE = 32, HIDDEN = 64, STRIKE = 128;
export const FLAGS = {BOLD, DIM, ITALIC, UNDERLINE, BLINK, INVERSE, HIDDEN, STRIKE};

const styleCache = new Map();
export function makeStyle(fg = -1, bg = -1, flags = 0) {
  const key = fg + '|' + bg + '|' + flags;
  let style = styleCache.get(key);
  if (!style) {
    style = Object.freeze({fg, bg, flags, key});
    if (styleCache.size < 4096) styleCache.set(key, style);
  }
  return style;
}
export const DEFAULT_STYLE = makeStyle();

const DEC_GRAPHICS = {
  '`': '◆', a: '▒', b: '␉', c: '␌', d: '␍', e: '␊', f: '°', g: '±', h: '␤', i: '␋', j: '┘', k: '┐', l: '┌',
  m: '└', n: '┼', o: '⎺', p: '⎻', q: '─', r: '⎼', s: '⎽', t: '├', u: '┤', v: '┴', w: '┬', x: '│', y: '≤',
  z: '≥', '{': 'π', '|': '≠', '}': '£', '~': '·'
};

const COMBINING = /^[\u0300-\u036f\u1ab0-\u1aff\u1dc0-\u1dff\u20d0-\u20ff\ufe20-\ufe2f\u200d\ufe0f]$/;

const GROUND = 0, ESC = 1, CSI = 2, OSC = 3, STR = 4, CHARSET = 5, ESC_HASH = 6;

// DEFAULT_COLORS mirrors the --term-* variables in app.css; colour queries are
// answered from it.
export const DEFAULT_COLORS = Object.freeze({
  fg: '#d7deea', bg: '#070b14', cursor: '#7aa2ff',
  ansi: Object.freeze(['#1b2333', '#f0716f', '#5fd18f', '#e8c15d', '#6a9bff', '#c48bf5', '#4fd1d9', '#c7cfdc',
    '#56627a', '#ff8f8d', '#8ae6ad', '#f6da86', '#94b6ff', '#dcadff', '#84e6ec', '#f4f7fb'])
});

function blankLine(cols, style = DEFAULT_STYLE) {
  return {chars: new Array(cols).fill(' '), styles: new Array(cols).fill(style), wrapped: false};
}

export class Screen {
  constructor(cols = 80, rows = 24, opts = {}) {
    this.cols = Math.max(2, cols | 0);
    this.rows = Math.max(1, rows | 0);
    this.scrollbackLimit = opts.scrollback ?? 5000;
    this.onScrollOff = opts.onScrollOff || null;
    this.onResponse = opts.onResponse || null;
    this.onClearScrollback = opts.onClearScrollback || null;
    this.onTitle = opts.onTitle || null;
    this.onBell = opts.onBell || null;
    this.colors = opts.colors || DEFAULT_COLORS;
    this.scrollback = [];
    this.reset();
  }

  reset() {
    this.lines = Array.from({length: this.rows}, () => blankLine(this.cols));
    this.x = 0;
    this.y = 0;
    this.wrapPending = false;
    this.style = DEFAULT_STYLE;
    this.top = 0;
    this.bottom = this.rows - 1;
    this.autowrap = true;
    this.insertMode = false;
    this.newlineMode = false;
    this.originMode = false;
    this.cursorVisible = true;
    this.appCursor = false;
    this.bracketedPaste = false;
    this.alt = null; // saved main screen while the alternate screen is active
    this.charsets = ['B', 'B'];
    this.activeCharset = 0;
    this.saved = null;
    this.tabs = this.defaultTabs(this.cols);
    this.state = GROUND;
    this.params = '';
    this.intermediates = '';
    this.oscData = '';
    this.charsetTarget = 0;
    this.lastChar = ' ';
    this.dirty = new Set();
    this.markAll();
  }

  defaultTabs(cols) {
    const tabs = new Array(cols).fill(false);
    for (let i = 8; i < cols; i += 8) tabs[i] = true;
    return tabs;
  }

  markAll() {
    for (let i = 0; i < this.rows; i++) this.dirty.add(i);
    this.allDirty = true;
  }

  get isAlt() {
    return this.alt !== null;
  }

  eraseStyle() {
    return this.style.bg === -1 ? DEFAULT_STYLE : makeStyle(-1, this.style.bg, 0);
  }

  // ---- text access --------------------------------------------------------

  lineText(y) {
    const line = this.lines[y];
    return line ? line.chars.join('').replace(/\s+$/, '') : '';
  }

  screenText() {
    const out = [];
    for (let y = 0; y < this.rows; y++) out.push(this.lineText(y));
    while (out.length && out[out.length - 1] === '') out.pop();
    return out.join('\n');
  }

  text() {
    const sb = this.scrollback.map(line => line.chars.join('').replace(/\s+$/, ''));
    const screen = this.screenText();
    return sb.concat(screen ? [screen] : []).join('\n');
  }

  // ---- input --------------------------------------------------------------

  write(data) {
    const text = String(data);
    for (const ch of text) this.feed(ch);
  }

  feed(ch) {
    const code = ch.codePointAt(0);
    switch (this.state) {
      case GROUND:
        if (code < 0x20 || code === 0x7f) return this.control(code);
        return this.print(ch);
      case ESC:
        return this.escape(ch, code);
      case CSI:
        if (code === 0x1b) {
          this.state = ESC;
          return;
        }
        if (code < 0x20) return this.control(code);
        if (code >= 0x40 && code <= 0x7e) {
          this.state = GROUND;
          return this.csi(ch);
        }
        if (code >= 0x20 && code <= 0x2f) this.intermediates += ch;
        else if (this.params.length < 256) this.params += ch;
        return;
      case OSC:
      case STR:
        if (code === 0x07) return this.endString('\x07');
        if (code === 0x1b) {
          this.endString('\x1b\\');
          this.state = ESC;
          return;
        }
        if (this.state === OSC && this.oscData.length < 4096) this.oscData += ch;
        return;
      case CHARSET:
        this.charsets[this.charsetTarget] = ch;
        this.state = GROUND;
        return;
      case ESC_HASH:
        if (ch === '8') this.alignmentTest();
        this.state = GROUND;
        return;
    }
  }

  // endString finishes an OSC or other string; st is its terminator (BEL or
  // ESC \), which replies repeat as xterm does.
  endString(st = '\x07') {
    if (this.state === OSC) {
      const m = /^(\d+);(.*)$/s.exec(this.oscData);
      if (m && (m[1] === '0' || m[1] === '2') && this.onTitle) this.onTitle(m[2]);
      else if (m && m[1] === '4') this.paletteQuery(m[2], st);
      else if (m && (m[1] === '10' || m[1] === '11' || m[1] === '12')) this.colorQuery(Number(m[1]), m[2], st);
    }
    this.oscData = '';
    this.state = GROUND;
  }

  // paletteQuery answers OSC 4 ; index ; ? pairs. Setting colours is ignored.
  paletteQuery(arg, st) {
    const parts = arg.split(';');
    for (let i = 0; i + 1 < parts.length; i += 2) {
      const n = /^\d{1,3}$/.test(parts[i]) ? Number(parts[i]) : -1;
      if (parts[i + 1] !== '?' || n < 0 || n > 255) continue;
      const color = xcolor(n < 16 ? this.colors.ansi[n] : paletteColor(n));
      if (color) this.respond('\x1b]4;' + n + ';' + color + st);
    }
  }

  // colorQuery answers OSC 10 (foreground), 11 (background) and 12 (cursor).
  // Each further ";?" queries the next of them, as in xterm.
  colorQuery(code, arg, st) {
    const parts = arg.split(';');
    for (let i = 0; i < parts.length && code + i <= 12; i++) {
      if (parts[i] !== '?') continue;
      const color = xcolor([this.colors.fg, this.colors.bg, this.colors.cursor][code + i - 10]);
      if (color) this.respond('\x1b]' + (code + i) + ';' + color + st);
    }
  }

  control(code) {
    switch (code) {
      case 0x07:
        if (this.onBell) this.onBell();
        return;
      case 0x08: // backspace moves left; the guest erases with BS SP BS or CSI K
        this.wrapPending = false;
        if (this.x > 0) this.x--;
        this.touchCursor();
        return;
      case 0x09:
        return this.tabForward(1);
      case 0x0a:
      case 0x0b:
      case 0x0c:
        if (this.newlineMode) this.x = 0;
        return this.lineFeed();
      case 0x0d:
        this.x = 0;
        this.wrapPending = false;
        this.touchCursor();
        return;
      case 0x0e:
        this.activeCharset = 1;
        return;
      case 0x0f:
        this.activeCharset = 0;
        return;
      case 0x1b:
        this.state = ESC;
        this.params = '';
        this.intermediates = '';
        return;
      default:
        return; // NUL, DEL and other C0 controls are ignored
    }
  }

  touchCursor() {
    this.dirty.add(this.y);
  }

  print(ch) {
    if (COMBINING.test(ch)) {
      const x = this.wrapPending ? this.x : Math.max(0, this.x - 1);
      const line = this.lines[this.y];
      line.chars[x] += ch;
      this.dirty.add(this.y);
      return;
    }
    const charset = this.charsets[this.activeCharset];
    if (charset === '0' && DEC_GRAPHICS[ch]) ch = DEC_GRAPHICS[ch];
    if (this.wrapPending) {
      if (this.autowrap) {
        this.lines[this.y].wrapped = true;
        this.x = 0;
        this.lineFeed();
      }
      this.wrapPending = false;
    }
    const line = this.lines[this.y];
    if (this.insertMode) {
      line.chars.splice(this.x, 0, ' ');
      line.styles.splice(this.x, 0, this.style);
      line.chars.length = this.cols;
      line.styles.length = this.cols;
    }
    line.chars[this.x] = ch;
    line.styles[this.x] = this.style;
    this.lastChar = ch;
    this.dirty.add(this.y);
    if (this.x >= this.cols - 1) {
      this.x = this.cols - 1;
      if (this.autowrap) this.wrapPending = true;
    } else {
      this.x++;
    }
  }

  lineFeed() {
    this.wrapPending = false;
    this.dirty.add(this.y);
    if (this.y === this.bottom) this.scrollUp(1);
    else if (this.y < this.rows - 1) this.y++;
    this.dirty.add(this.y);
  }

  reverseIndex() {
    this.wrapPending = false;
    this.dirty.add(this.y);
    if (this.y === this.top) this.scrollDown(1);
    else if (this.y > 0) this.y--;
    this.dirty.add(this.y);
  }

  scrollUp(n, top = this.top, bottom = this.bottom) {
    n = Math.min(Math.max(1, n), bottom - top + 1);
    for (let i = 0; i < n; i++) {
      const removed = this.lines.splice(top, 1)[0];
      this.lines.splice(bottom, 0, blankLine(this.cols, this.eraseStyle()));
      if (top === 0 && !this.alt) this.pushScrollback(removed);
    }
    for (let y = top; y <= bottom; y++) this.dirty.add(y);
  }

  scrollDown(n, top = this.top, bottom = this.bottom) {
    n = Math.min(Math.max(1, n), bottom - top + 1);
    for (let i = 0; i < n; i++) {
      this.lines.splice(bottom, 1);
      this.lines.splice(top, 0, blankLine(this.cols, this.eraseStyle()));
    }
    for (let y = top; y <= bottom; y++) this.dirty.add(y);
  }

  pushScrollback(line) {
    this.scrollback.push(line);
    if (this.scrollback.length > this.scrollbackLimit) this.scrollback.splice(0, this.scrollback.length - this.scrollbackLimit);
    if (this.onScrollOff) this.onScrollOff(line);
  }

  tabForward(n) {
    this.wrapPending = false;
    for (let i = 0; i < n; i++) {
      let x = this.x + 1;
      while (x < this.cols - 1 && !this.tabs[x]) x++;
      this.x = Math.min(x, this.cols - 1);
    }
    this.touchCursor();
  }

  tabBackward(n) {
    this.wrapPending = false;
    for (let i = 0; i < n; i++) {
      let x = this.x - 1;
      while (x > 0 && !this.tabs[x]) x--;
      this.x = Math.max(0, x);
    }
    this.touchCursor();
  }

  moveTo(x, y) {
    this.dirty.add(this.y);
    this.wrapPending = false;
    const minY = this.originMode ? this.top : 0;
    const maxY = this.originMode ? this.bottom : this.rows - 1;
    this.x = Math.max(0, Math.min(this.cols - 1, x));
    this.y = Math.max(minY, Math.min(maxY, y));
    this.dirty.add(this.y);
  }

  eraseCells(y, from, to) {
    const line = this.lines[y];
    const style = this.eraseStyle();
    for (let x = Math.max(0, from); x < Math.min(this.cols, to); x++) {
      line.chars[x] = ' ';
      line.styles[x] = style;
    }
    if (to >= this.cols) line.wrapped = false;
    this.dirty.add(y);
  }

  alignmentTest() {
    for (let y = 0; y < this.rows; y++) {
      this.lines[y] = {chars: new Array(this.cols).fill('E'), styles: new Array(this.cols).fill(DEFAULT_STYLE), wrapped: false};
    }
    this.moveTo(0, 0);
    this.markAll();
  }

  saveCursor() {
    this.saved = {x: this.x, y: this.y, style: this.style, originMode: this.originMode, charsets: this.charsets.slice(), activeCharset: this.activeCharset, wrapPending: this.wrapPending};
  }

  restoreCursor() {
    const s = this.saved;
    if (!s) {
      this.moveTo(0, 0);
      return;
    }
    this.style = s.style;
    this.originMode = s.originMode;
    this.charsets = s.charsets.slice();
    this.activeCharset = s.activeCharset;
    this.dirty.add(this.y);
    this.x = Math.min(s.x, this.cols - 1);
    this.y = Math.min(s.y, this.rows - 1);
    this.wrapPending = s.wrapPending;
    this.dirty.add(this.y);
  }

  enterAlt(saveCursor) {
    if (this.alt) return;
    if (saveCursor) this.saveCursor();
    this.alt = {lines: this.lines, x: this.x, y: this.y, top: this.top, bottom: this.bottom};
    this.lines = Array.from({length: this.rows}, () => blankLine(this.cols));
    this.top = 0;
    this.bottom = this.rows - 1;
    this.markAll();
  }

  exitAlt(restoreCursor) {
    if (!this.alt) return;
    const main = this.alt;
    this.alt = null;
    this.lines = this.fitLines(main.lines);
    this.top = 0;
    this.bottom = this.rows - 1;
    this.x = Math.min(main.x, this.cols - 1);
    this.y = Math.min(main.y, this.rows - 1);
    if (restoreCursor) this.restoreCursor();
    this.markAll();
  }

  fitLines(lines) {
    const out = lines.map(line => this.fitLine(line));
    while (out.length < this.rows) out.push(blankLine(this.cols));
    return out.slice(out.length - this.rows);
  }

  fitLine(line) {
    if (line.chars.length === this.cols) return line;
    const chars = line.chars.slice(0, this.cols);
    const styles = line.styles.slice(0, this.cols);
    while (chars.length < this.cols) {
      chars.push(' ');
      styles.push(DEFAULT_STYLE);
    }
    return {chars, styles, wrapped: line.wrapped};
  }

  resize(cols, rows) {
    cols = Math.max(2, cols | 0);
    rows = Math.max(1, rows | 0);
    if (cols === this.cols && rows === this.rows) return false;
    let lines = this.lines;
    if (rows < lines.length) {
      // Keep the cursor row visible by moving rows above it into scrollback.
      const shift = Math.max(0, this.y - (rows - 1));
      for (let i = 0; i < shift; i++) {
        const line = lines.shift();
        if (!this.alt) this.pushScrollback(line);
      }
      this.y -= shift;
      lines = lines.slice(0, rows);
    }
    this.cols = cols;
    this.rows = rows;
    this.lines = lines.map(line => this.fitLine(line));
    while (this.lines.length < rows) this.lines.push(blankLine(cols));
    if (this.alt) this.alt.lines = this.fitLines(this.alt.lines);
    this.tabs = this.defaultTabs(cols);
    this.top = 0;
    this.bottom = rows - 1;
    this.x = Math.min(this.x, cols - 1);
    this.y = Math.max(0, Math.min(this.y, rows - 1));
    this.wrapPending = false;
    this.dirty = new Set();
    this.markAll();
    return true;
  }

  // ---- escape sequences ---------------------------------------------------

  escape(ch) {
    this.state = GROUND;
    switch (ch) {
      case '[':
        this.state = CSI;
        this.params = '';
        this.intermediates = '';
        return;
      case ']':
        this.state = OSC;
        this.oscData = '';
        return;
      case 'P':
      case '_':
      case '^':
      case 'X':
        this.state = STR;
        return;
      case '(':
      case ')':
      case '*':
      case '+':
        this.charsetTarget = ch === '(' || ch === '*' ? 0 : 1;
        this.state = CHARSET;
        return;
      case '#':
        this.state = ESC_HASH;
        return;
      case '7':
        return this.saveCursor();
      case '8':
        return this.restoreCursor();
      case 'D':
        return this.lineFeed();
      case 'E':
        this.x = 0;
        return this.lineFeed();
      case 'M':
        return this.reverseIndex();
      case 'H':
        this.tabs[this.x] = true;
        return;
      case 'c':
        this.scrollback = [];
        if (this.onClearScrollback) this.onClearScrollback();
        return this.reset();
      case '\x1b':
        this.state = ESC;
        return;
      default:
        return; // ESC =, ESC >, ESC \ (ST) and unsupported sequences
    }
  }

  csi(final) {
    let prefix = '';
    let raw = this.params;
    if (raw && '?>=<'.includes(raw[0])) {
      prefix = raw[0];
      raw = raw.slice(1);
    }
    const parts = raw === '' ? [] : raw.split(';');
    const params = parts.map(p => {
      const n = parseInt(p.split(':')[0], 10);
      return Number.isFinite(n) ? n : 0;
    });
    const p = (i, def = 1) => (params[i] ? params[i] : def);
    const inter = this.intermediates;
    if (inter && final !== 'q' && final !== 'p') return;
    if (prefix === '?') return this.privateMode(final, params);
    if (prefix === '>' || prefix === '=') {
      if (final === 'c' && prefix === '>') this.respond('\x1b[>0;10;0c');
      return;
    }
    switch (final) {
      case 'A':
        return this.moveTo(this.x, Math.max(this.y - p(0), this.y >= this.top ? this.top : 0));
      case 'B':
      case 'e':
        return this.moveTo(this.x, Math.min(this.y + p(0), this.y <= this.bottom ? this.bottom : this.rows - 1));
      case 'C':
      case 'a':
        return this.moveTo(this.x + p(0), this.y);
      case 'D':
        return this.moveTo(this.x - p(0), this.y);
      case 'E':
        return this.moveTo(0, this.y + p(0));
      case 'F':
        return this.moveTo(0, this.y - p(0));
      case 'G':
      case '`':
        return this.moveTo(p(0) - 1, this.y);
      case 'H':
      case 'f': {
        const row = p(0) - 1 + (this.originMode ? this.top : 0);
        return this.moveTo(p(1) - 1, row);
      }
      case 'd':
        return this.moveTo(this.x, p(0) - 1 + (this.originMode ? this.top : 0));
      case 'I':
        return this.tabForward(p(0));
      case 'Z':
        return this.tabBackward(p(0));
      case 'J':
        return this.eraseDisplay(params[0] || 0);
      case 'K': {
        const mode = params[0] || 0;
        this.wrapPending = false;
        if (mode === 0) this.eraseCells(this.y, this.x, this.cols);
        else if (mode === 1) this.eraseCells(this.y, 0, this.x + 1);
        else if (mode === 2) this.eraseCells(this.y, 0, this.cols);
        return;
      }
      case '@': {
        const line = this.lines[this.y];
        const n = Math.min(p(0), this.cols - this.x);
        line.chars.splice(this.x, 0, ...new Array(n).fill(' '));
        line.styles.splice(this.x, 0, ...new Array(n).fill(this.eraseStyle()));
        line.chars.length = this.cols;
        line.styles.length = this.cols;
        this.wrapPending = false;
        this.dirty.add(this.y);
        return;
      }
      case 'P': {
        const line = this.lines[this.y];
        const n = Math.min(p(0), this.cols - this.x);
        line.chars.splice(this.x, n);
        line.styles.splice(this.x, n);
        const style = this.eraseStyle();
        while (line.chars.length < this.cols) {
          line.chars.push(' ');
          line.styles.push(style);
        }
        this.wrapPending = false;
        this.dirty.add(this.y);
        return;
      }
      case 'X':
        this.wrapPending = false;
        return this.eraseCells(this.y, this.x, this.x + p(0));
      case 'L':
        if (this.y >= this.top && this.y <= this.bottom) {
          this.scrollDown(p(0), this.y, this.bottom);
          this.x = 0;
          this.wrapPending = false;
        }
        return;
      case 'M':
        if (this.y >= this.top && this.y <= this.bottom) {
          this.scrollUp(p(0), this.y, this.bottom);
          this.x = 0;
          this.wrapPending = false;
        }
        return;
      case 'S':
        return this.scrollUp(p(0));
      case 'T':
        if (params.length <= 1) this.scrollDown(p(0));
        return;
      case 'b':
        for (let i = 0; i < Math.min(p(0), 4096); i++) this.print(this.lastChar);
        return;
      case 'g':
        if ((params[0] || 0) === 0) this.tabs[this.x] = false;
        else if (params[0] === 3) this.tabs.fill(false);
        return;
      case 'h':
      case 'l':
        for (const mode of params) {
          if (mode === 4) this.insertMode = final === 'h';
          else if (mode === 20) this.newlineMode = final === 'h';
        }
        return;
      case 'm':
        return this.sgr(raw);
      case 'n':
        if (params[0] === 5) this.respond('\x1b[0n');
        else if (params[0] === 6) {
          const row = this.y + 1 - (this.originMode ? this.top : 0);
          this.respond('\x1b[' + row + ';' + (this.x + 1) + 'R');
        }
        return;
      case 'c':
        if ((params[0] || 0) === 0) this.respond('\x1b[?62;22c');
        return;
      case 'r': {
        const top = p(0) - 1;
        const bottom = (params[1] ? params[1] : this.rows) - 1;
        if (top < bottom && bottom < this.rows) {
          this.top = top;
          this.bottom = bottom;
          this.moveTo(0, this.originMode ? top : 0);
        }
        return;
      }
      case 's':
        return this.saveCursor();
      case 'u':
        return this.restoreCursor();
      case 'p':
        if (inter === '!') {
          // DECSTR soft reset
          this.style = DEFAULT_STYLE;
          this.insertMode = false;
          this.originMode = false;
          this.autowrap = true;
          this.cursorVisible = true;
          this.appCursor = false;
          this.top = 0;
          this.bottom = this.rows - 1;
          this.touchCursor();
        }
        return;
      default:
        return;
    }
  }

  eraseDisplay(mode) {
    this.wrapPending = false;
    if (mode === 0) {
      this.eraseCells(this.y, this.x, this.cols);
      for (let y = this.y + 1; y < this.rows; y++) this.eraseCells(y, 0, this.cols);
    } else if (mode === 1) {
      for (let y = 0; y < this.y; y++) this.eraseCells(y, 0, this.cols);
      this.eraseCells(this.y, 0, this.x + 1);
    } else if (mode === 2) {
      for (let y = 0; y < this.rows; y++) this.eraseCells(y, 0, this.cols);
    } else if (mode === 3) {
      this.scrollback = [];
      if (this.onClearScrollback) this.onClearScrollback();
    }
  }

  privateMode(final, params) {
    if (final === 'n' && params[0] === 6) {
      this.respond('\x1b[?' + (this.y + 1) + ';' + (this.x + 1) + 'R');
      return;
    }
    if (final !== 'h' && final !== 'l') return;
    const on = final === 'h';
    for (const mode of params) {
      switch (mode) {
        case 1:
          this.appCursor = on;
          break;
        case 6:
          this.originMode = on;
          this.moveTo(0, on ? this.top : 0);
          break;
        case 7:
          this.autowrap = on;
          if (!on) this.wrapPending = false;
          break;
        case 25:
          this.cursorVisible = on;
          this.touchCursor();
          break;
        case 47:
        case 1047:
          if (on) this.enterAlt(false);
          else this.exitAlt(false);
          break;
        case 1049:
          if (on) this.enterAlt(true);
          else this.exitAlt(true);
          break;
        case 2004:
          this.bracketedPaste = on;
          break;
        default:
          break;
      }
    }
  }

  respond(text) {
    if (this.onResponse) this.onResponse(text);
  }

  sgr(raw) {
    const groups = raw === '' ? ['0'] : raw.split(';');
    let {fg, bg, flags} = this.style;
    const nums = [];
    for (const g of groups) {
      if (g.includes(':')) nums.push(g.split(':').map(v => (v === '' ? -1 : parseInt(v, 10))));
      else nums.push(parseInt(g || '0', 10) || 0);
    }
    const color = (i, sub) => {
      // Returns [color, consumed] for 38/48 extended colours.
      if (sub) {
        if (sub[1] === 5) return [clampColor(sub[2]), 0];
        if (sub[1] === 2) {
          const rgb = sub.length >= 6 ? sub.slice(3, 6) : sub.slice(2, 5);
          return [rgbHex(rgb), 0];
        }
        return [null, 0];
      }
      const mode = nums[i + 1];
      if (mode === 5) return [clampColor(nums[i + 2]), 2];
      if (mode === 2) return [rgbHex([nums[i + 2], nums[i + 3], nums[i + 4]]), 4];
      return [null, 0];
    };
    for (let i = 0; i < nums.length; i++) {
      const entry = nums[i];
      const sub = Array.isArray(entry) ? entry : null;
      const n = sub ? sub[0] : entry;
      if (n === 0) {
        fg = -1;
        bg = -1;
        flags = 0;
      } else if (n === 1) flags |= BOLD;
      else if (n === 2) flags |= DIM;
      else if (n === 3) flags |= ITALIC;
      else if (n === 4) {
        if (sub && sub[1] === 0) flags &= ~UNDERLINE;
        else flags |= UNDERLINE;
      } else if (n === 5 || n === 6) flags |= BLINK;
      else if (n === 7) flags |= INVERSE;
      else if (n === 8) flags |= HIDDEN;
      else if (n === 9) flags |= STRIKE;
      else if (n === 21) flags |= UNDERLINE;
      else if (n === 22) flags &= ~(BOLD | DIM);
      else if (n === 23) flags &= ~ITALIC;
      else if (n === 24) flags &= ~UNDERLINE;
      else if (n === 25) flags &= ~BLINK;
      else if (n === 27) flags &= ~INVERSE;
      else if (n === 28) flags &= ~HIDDEN;
      else if (n === 29) flags &= ~STRIKE;
      else if (n >= 30 && n <= 37) fg = n - 30;
      else if (n === 38) {
        const [c, used] = color(i, sub);
        if (c !== null) fg = c;
        i += used;
      } else if (n === 39) fg = -1;
      else if (n >= 40 && n <= 47) bg = n - 40;
      else if (n === 48) {
        const [c, used] = color(i, sub);
        if (c !== null) bg = c;
        i += used;
      } else if (n === 49) bg = -1;
      else if (n >= 90 && n <= 97) fg = n - 90 + 8;
      else if (n >= 100 && n <= 107) bg = n - 100 + 8;
    }
    this.style = makeStyle(fg, bg, flags);
  }
}

function clampColor(n) {
  return Number.isInteger(n) && n >= 0 && n <= 255 ? n : null;
}

function rgbHex(rgb) {
  if (rgb.some(v => !Number.isInteger(v) || v < 0 || v > 255)) return null;
  return '#' + rgb.map(v => v.toString(16).padStart(2, '0')).join('');
}

// xcolor formats #rrggbb as the X11 rgb:rrrr/gggg/bbbb form colour queries
// return.
function xcolor(hex) {
  const m = /^#([0-9a-f]{2})([0-9a-f]{2})([0-9a-f]{2})$/i.exec(hex || '');
  return m ? 'rgb:' + [m[1], m[2], m[3]].map(v => (v + v).toLowerCase()).join('/') : '';
}

export function paletteColor(index) {
  if (typeof index === 'string') return index;
  if (index < 16) return null;
  if (index < 232) {
    const i = index - 16;
    const steps = [0, 95, 135, 175, 215, 255];
    return rgbHex([steps[Math.floor(i / 36)], steps[Math.floor(i / 6) % 6], steps[i % 6]]);
  }
  const v = 8 + (index - 232) * 10;
  return rgbHex([v, v, v]);
}

// encodeKey translates a keyboard event into the byte sequence a VT terminal
// sends. It returns null when the browser should handle the key (copy/paste
// shortcuts, modifier-only presses).
export function encodeKey(ev, modes = {}) {
  const key = ev.key || '';
  const ctrl = !!ev.ctrlKey, alt = !!ev.altKey, shift = !!ev.shiftKey, meta = !!ev.metaKey;
  if (meta) return null;
  const lower = key.length === 1 ? key.toLowerCase() : key;
  if (ctrl && shift && (lower === 'c' || lower === 'v')) return null;
  const mod = 1 + (shift ? 1 : 0) + (alt ? 2 : 0) + (ctrl ? 4 : 0);
  const cursor = letter => (mod > 1 ? '\x1b[1;' + mod + letter : (modes.appCursor ? '\x1bO' : '\x1b[') + letter);
  const tilde = n => '\x1b[' + n + (mod > 1 ? ';' + mod : '') + '~';
  switch (key) {
    case 'Backspace':
      return ctrl ? '\x08' : alt ? '\x1b\x7f' : '\x7f';
    case 'Enter':
      return alt ? '\x1b\r' : '\r';
    case 'Tab':
      return shift ? '\x1b[Z' : '\t';
    case 'Escape':
      return '\x1b';
    case 'ArrowUp':
      return cursor('A');
    case 'ArrowDown':
      return cursor('B');
    case 'ArrowRight':
      return cursor('C');
    case 'ArrowLeft':
      return cursor('D');
    case 'Home':
      return cursor('H');
    case 'End':
      return cursor('F');
    case 'Insert':
      return tilde(2);
    case 'Delete':
      return tilde(3);
    case 'PageUp':
      return tilde(5);
    case 'PageDown':
      return tilde(6);
    case 'F1':
      return '\x1bOP';
    case 'F2':
      return '\x1bOQ';
    case 'F3':
      return '\x1bOR';
    case 'F4':
      return '\x1bOS';
    case 'F5':
      return tilde(15);
    case 'F6':
      return tilde(17);
    case 'F7':
      return tilde(18);
    case 'F8':
      return tilde(19);
    case 'F9':
      return tilde(20);
    case 'F10':
      return tilde(21);
    case 'F11':
      return tilde(23);
    case 'F12':
      return tilde(24);
    default:
      break;
  }
  if ([...key].length !== 1) return null;
  if (ctrl && !alt) {
    if (lower >= 'a' && lower <= 'z') return String.fromCharCode(lower.charCodeAt(0) - 96);
    const map = {'@': '\x00', ' ': '\x00', '2': '\x00', '[': '\x1b', '3': '\x1b', '\\': '\x1c', '4': '\x1c', ']': '\x1d', '5': '\x1d', '^': '\x1e', '6': '\x1e', '_': '\x1f', '-': '\x1f', '7': '\x1f', '/': '\x1f', '?': '\x7f', '8': '\x7f'};
    return map[key] ?? null;
  }
  if (alt && !ctrl) return '\x1b' + key;
  return key; // includes AltGr (Ctrl+Alt) composed characters
}

export function normalizePaste(text, bracketed) {
  const body = String(text).replace(/\r\n/g, '\r').replace(/\n/g, '\r');
  if (!bracketed) return body;
  return '\x1b[200~' + body.replace(/\x1b\[20[01]~/g, '') + '\x1b[201~';
}

// ---- DOM renderer -------------------------------------------------------------

function styleClasses(style) {
  const cls = [];
  let fg = style.fg, bg = style.bg;
  const f = style.flags;
  if (f & INVERSE) {
    [fg, bg] = [bg, fg];
    if (fg === -1) cls.push('t-ifg');
    if (bg === -1) cls.push('t-ibg');
  }
  if (typeof fg === 'number' && fg >= 0 && fg < 16) cls.push('t-f' + fg);
  if (typeof bg === 'number' && bg >= 0 && bg < 16) cls.push('t-b' + bg);
  if (f & BOLD) cls.push('t-bold');
  if (f & DIM) cls.push('t-dim');
  if (f & ITALIC) cls.push('t-italic');
  if (f & UNDERLINE) cls.push('t-under');
  if (f & STRIKE) cls.push('t-strike');
  if (f & HIDDEN) cls.push('t-hidden');
  if (f & BLINK) cls.push('t-blink');
  return {cls: cls.join(' '), fg: fg === -1 ? null : paletteColor(fg), bg: bg === -1 ? null : paletteColor(bg)};
}

function renderLine(el, line, cursorX) {
  let end = line.chars.length;
  while (end > 0 && line.chars[end - 1] === ' ' && line.styles[end - 1] === DEFAULT_STYLE) end--;
  if (cursorX !== undefined && cursorX + 1 > end) end = cursorX + 1;
  const frag = document.createDocumentFragment();
  let i = 0;
  while (i < end) {
    const style = line.styles[i] || DEFAULT_STYLE;
    let text = '';
    let j = i;
    while (j < end && (line.styles[j] || DEFAULT_STYLE) === style && j !== cursorX) {
      text += line.chars[j] ?? ' ';
      j++;
    }
    if (j === i) {
      // Cursor cell.
      const span = document.createElement('span');
      const s = styleClasses(style);
      span.className = 'term-cursor' + (s.cls ? ' ' + s.cls : '');
      span.textContent = line.chars[i] ?? ' ';
      frag.appendChild(span);
      i++;
      continue;
    }
    if (style === DEFAULT_STYLE) {
      frag.appendChild(document.createTextNode(text));
    } else {
      const span = document.createElement('span');
      const s = styleClasses(style);
      if (s.cls) span.className = s.cls;
      if (s.fg) span.style.color = s.fg;
      if (s.bg) span.style.backgroundColor = s.bg;
      span.textContent = text;
      frag.appendChild(span);
    }
    i = j;
  }
  el.replaceChildren(frag);
}

export class Terminal {
  constructor(container, opts = {}) {
    this.container = container;
    this.readOnly = !!opts.readOnly;
    this.onData = opts.onData || (() => {});
    this.onResize = opts.onResize || null;
    this.fixedCols = opts.cols || 0;
    this.maxScrollbackRows = opts.scrollback || 5000;
    this.fontSize = opts.fontSize || 14;
    this.replaying = false;
    this.pendingScroll = [];
    this.selecting = false;
    this.frame = 0;

    this.root = document.createElement('div');
    this.root.className = 'term';
    this.viewport = document.createElement('div');
    this.viewport.className = 'term-viewport';
    this.scrollEl = document.createElement('div');
    this.scrollEl.className = 'term-scrollback';
    this.screenEl = document.createElement('div');
    this.screenEl.className = 'term-screen';
    this.measureEl = document.createElement('span');
    this.measureEl.className = 'term-measure';
    this.measureEl.textContent = 'WWWWWWWWWW';
    this.input = document.createElement('textarea');
    this.input.className = 'term-input';
    this.input.setAttribute('autocapitalize', 'off');
    this.input.setAttribute('autocomplete', 'off');
    this.input.setAttribute('autocorrect', 'off');
    this.input.setAttribute('spellcheck', 'false');
    this.input.setAttribute('aria-label', 'Terminal input');
    this.viewport.append(this.scrollEl, this.screenEl);
    this.root.append(this.viewport, this.measureEl, this.input);
    container.appendChild(this.root);
    this.setFontSize(this.fontSize);

    this.screen = new Screen(80, 24, {
      scrollback: this.maxScrollbackRows,
      onScrollOff: line => this.pendingScroll.push(line),
      onClearScrollback: () => {
        this.pendingScroll = [];
        this.scrollEl.replaceChildren();
      },
      onResponse: text => {
        if (!this.readOnly && !this.replaying) this.onData(text);
      },
      onBell: () => {
        this.root.classList.remove('bell');
        void this.root.offsetWidth;
        this.root.classList.add('bell');
      }
    });
    this.rowEls = [];
    this.syncRows();
    this.bind();
    this.resizeObserver = new ResizeObserver(() => this.fit());
    this.resizeObserver.observe(this.root);
    this.fit();
    this.setReadOnly(this.readOnly);
  }

  bind() {
    this.input.addEventListener('keydown', ev => this.onKeyDown(ev));
    this.input.addEventListener('compositionend', ev => {
      if (ev.data) this.send(ev.data);
      this.input.value = '';
    });
    this.input.addEventListener('input', ev => {
      if (ev.isComposing) return;
      const value = this.input.value;
      this.input.value = '';
      if (value) this.send(value.replace(/\n/g, '\r'));
    });
    this.input.addEventListener('paste', ev => {
      const text = ev.clipboardData ? ev.clipboardData.getData('text') : '';
      ev.preventDefault();
      if (text) this.send(normalizePaste(text, this.screen.bracketedPaste));
    });
    this.input.addEventListener('focus', () => this.root.classList.add('focused'));
    this.input.addEventListener('blur', () => this.root.classList.remove('focused'));
    this.viewport.addEventListener('mousedown', () => {
      this.selecting = true;
    });
    window.addEventListener('mouseup', this.onMouseUp = () => {
      if (!this.selecting) return;
      this.selecting = false;
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed) this.focus();
      this.schedule();
    });
  }

  onKeyDown(ev) {
    if (ev.isComposing || ev.keyCode === 229) return;
    const lower = (ev.key || '').toLowerCase();
    const sel = window.getSelection();
    const hasSelection = sel && !sel.isCollapsed && this.root.contains(sel.anchorNode);
    if ((ev.ctrlKey || ev.metaKey) && lower === 'c' && (ev.shiftKey || ev.metaKey || hasSelection)) {
      if (hasSelection) {
        ev.preventDefault();
        copySelection(sel.toString());
      }
      return;
    }
    if (this.readOnly) {
      if (!(ev.ctrlKey || ev.metaKey)) ev.preventDefault();
      return;
    }
    const seq = encodeKey(ev, {appCursor: this.screen.appCursor});
    if (seq === null) return;
    ev.preventDefault();
    this.send(seq);
  }

  send(text) {
    if (this.readOnly || !text) return;
    this.scrollToBottom();
    this.onData(text);
  }

  setReadOnly(value) {
    this.readOnly = !!value;
    this.root.classList.toggle('read-only', this.readOnly);
    this.input.readOnly = this.readOnly;
  }

  setFontSize(px) {
    this.fontSize = Math.max(9, Math.min(28, px | 0));
    this.root.style.setProperty('--term-font-size', this.fontSize + 'px');
    this.charWidth = 0;
    if (this.screen) this.fit();
  }

  setColumns(cols) {
    this.fixedCols = cols | 0;
    this.fit();
  }

  measure() {
    const rect = this.measureEl.getBoundingClientRect();
    if (rect.width > 0) {
      this.charWidth = rect.width / 10;
      this.lineHeight = rect.height;
    }
    return this.charWidth > 0;
  }

  fit() {
    if (!this.measure()) return;
    const style = getComputedStyle(this.viewport);
    const padX = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight);
    const padY = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
    const width = this.viewport.clientWidth - padX - 14;
    const height = this.viewport.clientHeight - padY;
    const fitCols = Math.max(20, Math.floor(width / this.charWidth));
    const cols = this.fixedCols || fitCols;
    const rows = Math.max(5, Math.floor(height / this.lineHeight));
    this.root.classList.toggle('fixed-cols', !!this.fixedCols);
    this.screenEl.style.minWidth = this.fixedCols ? (cols * this.charWidth) + 'px' : '';
    if (this.screen.resize(cols, rows)) {
      this.syncRows();
      this.schedule();
      if (this.onResize) this.onResize(cols, rows);
    }
  }

  get size() {
    return {cols: this.screen.cols, rows: this.screen.rows};
  }

  syncRows() {
    while (this.rowEls.length < this.screen.rows) {
      const el = document.createElement('div');
      el.className = 'term-row';
      this.screenEl.appendChild(el);
      this.rowEls.push(el);
    }
    while (this.rowEls.length > this.screen.rows) this.rowEls.pop().remove();
    this.screen.markAll();
  }

  write(text, opts = {}) {
    if (!text) return;
    this.replaying = !!opts.replay;
    try {
      this.screen.write(text);
    } finally {
      this.replaying = false;
    }
    this.schedule();
  }

  schedule() {
    if (this.frame) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = 0;
      this.render();
    });
  }

  atBottom() {
    const v = this.viewport;
    return v.scrollHeight - v.scrollTop - v.clientHeight < this.lineHeight * 1.5 + 2;
  }

  scrollToBottom() {
    this.viewport.scrollTop = this.viewport.scrollHeight;
  }

  render() {
    if (this.selecting) return; // re-rendering would destroy an in-progress selection
    const stick = this.atBottom();
    const s = this.screen;
    if (this.pendingScroll.length) {
      const lines = this.pendingScroll.splice(0, this.pendingScroll.length).slice(-this.maxScrollbackRows);
      const frag = document.createDocumentFragment();
      for (const line of lines) {
        const el = document.createElement('div');
        el.className = 'term-row';
        renderLine(el, line);
        frag.appendChild(el);
      }
      this.scrollEl.appendChild(frag);
      let excess = this.scrollEl.childElementCount - this.maxScrollbackRows;
      while (excess-- > 0) this.scrollEl.firstElementChild.remove();
    }
    this.root.classList.toggle('alt-screen', s.isAlt);
    if (this.lastCursorY !== undefined && this.lastCursorY !== s.y) s.dirty.add(this.lastCursorY);
    s.dirty.add(s.y);
    for (const y of s.dirty) {
      const el = this.rowEls[y];
      if (!el || !s.lines[y]) continue;
      renderLine(el, s.lines[y], s.cursorVisible && y === s.y ? s.x : undefined);
    }
    s.dirty.clear();
    s.allDirty = false;
    this.lastCursorY = s.y;
    this.positionInput();
    if (stick) this.scrollToBottom();
  }

  positionInput() {
    const top = this.screenEl.offsetTop + this.screen.y * this.lineHeight - this.viewport.scrollTop;
    this.input.style.transform = 'translate(' + Math.round(this.screen.x * this.charWidth) + 'px,' + Math.max(0, Math.round(top)) + 'px)';
  }

  clear() {
    this.screen.scrollback = [];
    this.pendingScroll = [];
    this.scrollEl.replaceChildren();
    this.screen.reset();
    this.schedule();
  }

  text() {
    return this.screen.text();
  }

  focus() {
    this.input.focus({preventScroll: true});
  }

  dispose() {
    if (this.frame) cancelAnimationFrame(this.frame);
    this.resizeObserver.disconnect();
    window.removeEventListener('mouseup', this.onMouseUp);
    this.root.remove();
  }
}

function copySelection(text) {
  if (navigator.clipboard && window.isSecureContext) {
    navigator.clipboard.writeText(text).catch(() => document.execCommand('copy'));
  } else {
    document.execCommand('copy');
  }
}
