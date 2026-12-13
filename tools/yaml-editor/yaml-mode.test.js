import assert from 'node:assert/strict';
import test from 'node:test';
import { EditorState } from '@codemirror/state';
import { ensureSyntaxTree } from '@codemirror/language';
import { classHighlighter, highlightTree } from '@lezer/highlight';
import { yamlLanguage } from '@codemirror/lang-yaml';
import { yamlMode } from './yaml-mode.js';

function highlights(tree) {
  const spans = [];
  highlightTree(tree, classHighlighter, (from, to, style) => spans.push({ from, to, style }));
  return spans;
}

function checkHighlights(state) {
  const tree = ensureSyntaxTree(state, state.doc.length, 3000);
  assert.ok(tree, 'background parsing completed');
  const fresh = yamlLanguage.parser.parse(state.doc.toString());
  const expected = highlights(fresh);
  const actual = highlights(tree);
  for (let i = 0; i < expected.length; i++) {
    assert.deepEqual(actual[i], expected[i], 'Highlight at line ' + state.doc.lineAt(expected[i].from).number);
  }
  assert.equal(actual.length, expected.length);
}

test('background parsing retains comments after the first YAML mapping entry', () => {
  const doc = [
    '# Server configuration',
    '_version: 8',
    '',
    '# Language of the plugin.',
    '# Available languages: en_US, de_DE, ru_RU, vi_VN',
    'language: en_US',
    'message: |',
    '  # This is literal text',
    ...Array.from({ length: 700 }, (_, i) => `option_${i}: true`),
  ].join('\n');
  const state = EditorState.create({ doc, extensions: [yamlMode] });
  checkHighlights(state);
  checkHighlights(state.update({ changes: { from: state.doc.line(1).to, insert: ' updated' } }).state);
});

test('editing different sections preserves inline and nested YAML highlighting', () => {
  const groups = Array.from({ length: 18 }, (_, group) => {
    const items = Array.from({ length: 30 }, (_, index) => {
      const i = group * 30 + index;
      return `# option ${i}\nitem${i}: ${i} # value ${i}\nlist${i}:\n  # message\n  - example\n  - "ok" # another`;
    });
    return `group${group}:\n  ${items.join('\n').replaceAll('\n', '\n  ')}`;
  });
  let state = EditorState.create({ doc: groups.join('\n'), extensions: [yamlMode] });
  checkHighlights(state);
  for (let i = 1; i <= 6; i++) {
    const line = state.doc.line(1 + Math.floor(i * state.doc.lines / 8));
    state = state.update({ changes: { from: line.to, insert: ' ' } }).state;
    checkHighlights(state);
  }
});
