import { Compartment, EditorState } from '@codemirror/state';
import { Decoration, EditorView, ViewPlugin, drawSelection, highlightActiveLine, keymap, lineNumbers } from '@codemirror/view';
import { defaultKeymap, history, historyKeymap } from '@codemirror/commands';
import { HighlightStyle, bracketMatching, indentOnInput, indentUnit, syntaxHighlighting, syntaxTree } from '@codemirror/language';
import { yamlMode } from './yaml-mode.js';
import { json } from '@codemirror/lang-json';
import { xml } from '@codemirror/lang-xml';
import { markdown } from '@codemirror/lang-markdown';
import { properties } from '@codemirror/legacy-modes/mode/properties';
import { toml } from '@codemirror/legacy-modes/mode/toml';
import { shell } from '@codemirror/legacy-modes/mode/shell';
import { json as jsonComments } from '@codemirror/legacy-modes/mode/javascript';
import { StreamLanguage, foldGutter, foldKeymap, foldService } from '@codemirror/language';
import { openSearchPanel, search, searchKeymap } from '@codemirror/search';
import { MergeView } from '@codemirror/merge';
import { lintGutter, setDiagnostics } from '@codemirror/lint';
import { tags } from '@lezer/highlight';

const colors = HighlightStyle.define([
  { tag: [tags.heading, tags.strong], class: 'token-key token-strong' },
  { tag: tags.emphasis, class: 'token-emphasis' },
  { tag: [tags.link, tags.url], class: 'token-tag token-link' },
  { tag: [tags.quote, tags.monospace, tags.attributeValue], class: 'token-string' },
  { tag: [tags.attributeName, tags.definition(tags.variableName)], class: 'token-key' },
  { tag: [tags.propertyName, tags.definition(tags.propertyName)], class: 'token-key' },
  { tag: [tags.content, tags.string, tags.special(tags.string)], class: 'token-string' },
  { tag: [tags.number, tags.integer, tags.float], class: 'token-number' },
  { tag: [tags.bool, tags.null, tags.atom, tags.keyword], class: 'token-literal' },
  { tag: [tags.comment, tags.lineComment, tags.blockComment], class: 'token-comment' },
  { tag: [tags.labelName, tags.tagName, tags.typeName, tags.meta, tags.variableName, tags.definition(tags.variableName)], class: 'token-tag' },
  { tag: [tags.punctuation, tags.separator, tags.bracket, tags.operator], class: 'token-punctuation' },
  { tag: tags.invalid, class: 'token-invalid' },
]);

const numeric = /^[+-]?(?:0x[0-9a-f]+|0o[0-7]+|(?:\d+(?:\.\d*)?|\.\d+)(?:e[+-]?\d+)?|\.inf|\.nan)$/i;
const literal = /^(?:true|false|null|~)$/i;
const numberMark = Decoration.mark({ class: 'yaml-number' });
const literalMark = Decoration.mark({ class: 'yaml-literal' });

function yamlDecorations(view) {
  const tree = syntaxTree(view.state);
  const marks = [];
  for (const { from, to } of view.visibleRanges) {
    tree.iterate({ from, to, enter(node) {
      if (node.name !== 'Literal' || node.node.parent?.name === 'Key') return;
      const value = view.state.sliceDoc(node.from, node.to);
      if (numeric.test(value)) marks.push(numberMark.range(node.from, node.to));
      else if (literal.test(value)) marks.push(literalMark.range(node.from, node.to));
    } });
  }
  return Decoration.set(marks, true);
}

const yamlColors = ViewPlugin.fromClass(class {
  constructor(view) {
    this.decorations = yamlDecorations(view);
  }
  update(update) {
    if (update.docChanged || update.viewportChanged || syntaxTree(update.startState) !== syntaxTree(update.state)) {
      this.decorations = yamlDecorations(update.view);
    }
  }
}, { decorations: (plugin) => plugin.decorations });

const log = StreamLanguage.define({
  token(stream) {
    const line = stream.string;
    stream.skipToEnd();
    if (/\b(ERROR|FATAL|SEVERE)\b/i.test(line)) return 'invalid';
    if (/\bWARN(ING)?\b/i.test(line)) return 'number';
    if (/\b(DEBUG|TRACE)\b/i.test(line)) return 'comment';
    return /\bINFO\b/i.test(line) ? 'string' : null;
  },
});

const hocon = StreamLanguage.define({
  startState: () => ({ depth: 0, multiline: false }),
  token(stream, state) {
    if (state.multiline || stream.match('"""')) {
      state.multiline = !stream.match(/^.*?"""/);
      if (state.multiline) stream.skipToEnd();
      return 'string';
    }
    if (stream.eatSpace()) return null;
    if (stream.match(/^(#|\/\/).*/)) return 'comment';
    if (stream.match(/^\$\{[^}]*\}/)) return 'variableName';
    if (stream.match(/^"(?:[^"\\]|\\.)*"/)) return stream.match(/^\s*[:={]/, false) ? 'propertyName' : 'string';
    if (stream.match(/^[\w.-]+(?=\s*[:={])/)) return 'propertyName';
    if (stream.match(/^(true|false|null|include)\b/)) return 'keyword';
    if (stream.match(/^-?\d+(\.\d+)?/)) return 'number';
    if (stream.match(/^[\w.-]+/)) return 'string';
    const ch = stream.next();
    if ('[{'.includes(ch)) state.depth++;
    if (']}'.includes(ch)) state.depth = Math.max(0, state.depth - 1);
    return 'punctuation';
  },
  indent: (state, after, context) => Math.max(0, state.depth - Number(/^[}\]]/.test(after))) * context.unit,
});

const shellMode = StreamLanguage.define(shell);
const modes = {
  shell: shellMode, bash: shellMode,
  yaml: [yamlMode, yamlColors], json: json(), jsonc: StreamLanguage.define(jsonComments),
  ini: StreamLanguage.define(properties), properties: StreamLanguage.define(properties),
  toml: StreamLanguage.define(toml), xml: xml(), markdown: markdown(), hocon, log, text: [],
};

const indentationFold = foldService.of((state, from, to) => {
  const line = state.doc.lineAt(from);
  const indent = line.text.search(/\S/);
  if (indent < 0) return null;
  let end = to;
  for (let i = line.number + 1; i <= state.doc.lines; i++) {
    const next = state.doc.line(i);
    const offset = next.text.search(/\S/);
    if (offset < 0) continue;
    if (offset <= indent) break;
    end = next.to;
  }
  return end > to ? { from: to, to: end } : null;
});

export function compare({ parent, original, draft, nonce, format }) {
  const extensions = [EditorView.cspNonce.of(nonce), EditorState.readOnly.of(true), EditorView.editable.of(false),
    lineNumbers(), modes[format], syntaxHighlighting(colors), EditorView.lineWrapping];
  return new MergeView({ parent, a: { doc: original, extensions }, b: { doc: draft, extensions } });
}

export function createEditor({ parent, text, nonce, editable, onChange, format }) {
  const access = new Compartment();
  const language = new Compartment();
  const editState = (allowed) => [EditorView.editable.of(allowed), EditorState.readOnly.of(!allowed)];
  const view = new EditorView({
    parent,
    doc: text,
    extensions: [
      access.of(editState(editable)), EditorView.cspNonce.of(nonce),
      EditorView.contentAttributes.of({
        'aria-label': 'File contents',
        'aria-describedby': editable ? 'file-yaml-syntax' : 'file-preview-status',
        spellcheck: 'false',
      }),
      lineNumbers(), highlightActiveLine(), drawSelection(), history(),
      indentUnit.of('  '), indentOnInput(), bracketMatching(),
      search({ top: true }), foldGutter(), indentationFold,
      keymap.of([...searchKeymap, ...foldKeymap, ...defaultKeymap, ...historyKeymap]),
      language.of(modes[format]), syntaxHighlighting(colors), lintGutter(),
      EditorView.updateListener.of((update) => {
        if (update.docChanged) onChange(update.state.doc.toString());
      }),
    ],
  });
  return {
    text: () => view.state.doc.toString(),
    selection: () => {
      const { from, to } = view.state.selection.main;
      return { from, to };
    },
    find: () => openSearchPanel(view),
    setFormat: (name) => view.dispatch({ effects: language.reconfigure(modes[name]) }),
    replace: (text) => view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: text } }),
    setReadOnly: (readOnly) => view.dispatch({ effects: access.reconfigure(editState(!readOnly)) }),
    setError(message, lineNumber) {
      const line = view.state.doc.line(Math.max(1, Math.min(lineNumber || 1, view.state.doc.lines)));
      view.dispatch(setDiagnostics(view.state, message ? [{ from: line.from, to: line.to, severity: 'error', message }] : []));
    },
    destroy: () => view.destroy(),
  };
}
