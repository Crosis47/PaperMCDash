import { build } from 'esbuild';
import { readFile, readdir, writeFile } from 'node:fs/promises';

await bundle('editor.js', 'yaml-editor', 'dashboardYAML');
await bundle('markdown.js', 'ai-markdown', 'dashboardMarkdown');

async function bundle(source, name, globalName) {
  const output = '../../web/' + name + '.js';
  const result = await build({
    entryPoints: [source],
    outfile: output,
    bundle: true,
    minify: true,
    format: 'iife',
    globalName,
    metafile: true,
    legalComments: 'inline',
    banner: { js: `// Generated from tools/yaml-editor/${source}. See ${name}.js.LEGAL.txt.` },
  });
  const packages = new Set();
  for (const input of Object.keys(result.metafile.inputs)) {
    const match = /^node_modules\/((?:@[^/]+\/)?[^/]+)\//.exec(input);
    if (match) packages.add(match[1]);
  }
  const notices = [];
  for (const name of [...packages].sort()) {
    const directory = `node_modules/${name}`;
    const license = (await readdir(directory)).find((file) => /^licen[cs]e(?:[.-].+)?$/i.test(file));
    if (!license) throw new Error(`Missing license for ${name}`);
    notices.push(`${name}\n\n${(await readFile(`${directory}/${license}`, 'utf8')).trim()}`);
  }
  await writeFile(`${output}.LEGAL.txt`, notices.join('\n\n--------------------\n\n') + '\n');
}
