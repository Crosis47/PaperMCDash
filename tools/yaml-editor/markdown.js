import MarkdownIt from 'markdown-it';

const parser = new MarkdownIt({html: false});
const containers = new Set([
  'p', 'blockquote', 'ul', 'ol', 'li', 'strong', 'em', 's', 'a',
  'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'table', 'thead', 'tbody', 'tr', 'th', 'td',
]);

// Only construct supported elements. Never insert raw HTML or load embedded media.
function appendTokens(root, tokens) {
  const stack = [root];
  for (const token of tokens) {
    const parent = stack.at(-1);
    if (token.nesting < 0) {
      stack.pop();
    } else if (token.nesting > 0) {
      if (token.hidden || !containers.has(token.tag)) {
        stack.push(parent);
        continue;
      }
      const node = document.createElement(token.tag);
      if (token.tag === 'a') {
        const href = token.attrGet('href');
        if (/^https?:\/\//i.test(href)) {
          node.href = href;
          node.target = '_blank';
          node.rel = 'noopener noreferrer';
        }
      } else if (token.tag === 'ol' && token.attrGet('start')) {
        node.start = Number(token.attrGet('start'));
      } else if (token.tag === 'th' || token.tag === 'td') {
        const align = token.attrGet('style')?.split(':')[1];
        if (align === 'center' || align === 'right') node.dataset.align = align;
      }
      if (token.tag === 'table') {
        const wrapper = document.createElement('div');
        wrapper.className = 'ai-table';
        wrapper.append(node);
        parent.append(wrapper);
      } else {
        parent.append(node);
      }
      stack.push(node);
    } else if (token.type === 'inline') {
      appendTokens(parent, token.children);
    } else if (token.type === 'fence' || token.type === 'code_block') {
      const pre = document.createElement('pre');
      const code = document.createElement('code');
      code.textContent = token.content;
      pre.append(code);
      parent.append(pre);
    } else if (token.type === 'code_inline') {
      const code = document.createElement('code');
      code.textContent = token.content;
      parent.append(code);
    } else if (token.type === 'hr' || token.type === 'hardbreak' || token.type === 'softbreak') {
      parent.append(document.createElement(token.type === 'hr' ? 'hr' : 'br'));
    } else {
      parent.append(token.content);
    }
  }
}

export function render(text) {
  const root = document.createElement('div');
  root.className = 'ai-markdown';
  try {
    appendTokens(root, parser.parse(text, {}));
  } catch {
    const fallback = document.createElement('pre');
    fallback.textContent = text;
    root.replaceChildren(fallback);
  }
  return root;
}
