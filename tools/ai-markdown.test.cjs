const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const source = require('node:fs').readFileSync(require.resolve('../web/ai-markdown.js'), 'utf8');

function render(text) {
  const nodes = [];
  const document = {
    createElement(tag) {
      const node = {
        tag, dataset: {}, children: [],
        append(...items) { this.children.push(...items); },
        replaceChildren(...items) { this.children = items; },
      };
      nodes.push(node);
      return node;
    },
  };
  const env = {document};
  vm.runInNewContext(source, env);
  env.dashboardMarkdown.render(text);
  return tag => nodes.filter(node => node.tag === tag);
}

test('conversation formats headings, aligned tables and code without altering indentation', () => {
  const get = render('### Health\n\n|Metric|Value|\n|---|---:|\n|TPS|**20**|\n\n```yaml\n  enabled: true\n```');
  assert.equal(get('h3')[0].children[0], 'Health');
  assert.equal(get('table').length, 1);
  assert.equal(get('td')[1].dataset.align, 'right');
  assert.equal(get('strong')[0].children[0], '20');
  assert.equal(get('pre')[0].children[0].textContent, '  enabled: true\n');
});

test('conversation ignores active content and only links to HTTP(S)', () => {
  const get = render('<script>alert(1)</script> ![image](https://example.org/i) [bad](javascript:alert(1)) [local](/files) [docs](https://example.org/docs)');
  assert.equal(get('script').length, 0);
  assert.equal(get('img').length, 0);
  const links = get('a').filter(node => node.href);
  assert.equal(links.length, 1);
  assert.equal(links[0].href, 'https://example.org/docs');
  assert.equal(links[0].rel, 'noopener noreferrer');
});
