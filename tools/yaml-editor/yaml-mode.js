import { yamlLanguage } from '@codemirror/lang-yaml';

// Lezer can omit comments at reused YAML subtree boundaries. Start with
// fresh input while preserving CodeMirror's viewport and time budgets.
export const yamlMode = yamlLanguage.configure({
  wrap(parse, input, fragments, ranges) {
    return fragments.length ? yamlLanguage.parser.startParse(input, [], ranges) : parse;
  },
});
