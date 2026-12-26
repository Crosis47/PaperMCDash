"""Build a disposable detailed sampler variant, leaving the checkout untouched."""
import pathlib, shutil, subprocess, sys
base = pathlib.Path(__file__).resolve().parents[2]
out = base / 'target/tick-lab/variant'
out.mkdir()
shutil.copytree(base / 'src', out / 'src')
shutil.copy(base / 'pom.xml', out)
path = next(out.rglob('SpikeRecorder.java'))
s = path.read_text()
i = s.index('    private PathSample stack(')
j = s.index('        Collections.reverse(frames);', i)
head = s[i:s.index('        var frames', i)]
path.write_text(s[:i] + """
    // Only the single sampler thread uses this table. No Class or ClassLoader references.
    private record Symbol(String type,String method,String loader,String text,String plugin){}
    private final Symbol[] symbols = new Symbol[1024];

""" + head + """
        int depth = Math.min(48, stack.length);
        var frames = new ArrayList<String>(depth);
        String plugin = null;
        for (int i=0; i<depth; i++) {
            var frame = stack[i];
            String type = frame.getClassName(), method = frame.getMethodName(), loader = frame.getClassLoaderName();
            int slot = (31 * type.hashCode() + method.hashCode()) & (symbols.length-1);
            Symbol sym = symbols[slot];
            if (sym == null || !type.equals(sym.type) || !method.equals(sym.method) || !Objects.equals(loader,sym.loader)) {
                String owner = owners.get(loader);
                if (owner == null) owner = packages.packageOwner(type);
                symbols[slot] = sym = new Symbol(type,method,loader,label(type+"."+method),owner);
            }
            frames.add(sym.text);
            if (plugin == null) plugin = sym.plugin;
        }
""" + s[j:])
subprocess.run([shutil.which('mvn'), '-o', '-B', '-ntp', '-Drevision=0.2.0-beta.49-cache-lab', 'package'],cwd=out,check=True)
