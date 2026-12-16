const moduleMap = {};
const moduleCache = Object.create(null);

function parseSemver(str) {
  const clean = String(str || '').trim().replace(/^v/, '');
  const [main, pre] = clean.split('-');
  const parts = main.split('.').map((n) => parseInt(n, 10) || 0);
  return {
    major: parts[0] || 0,
    minor: parts[1] || 0,
    patch: parts[2] || 0,
    pre: pre || '',
  };
}

function cmpSemver(a, b) {
  if (a.major !== b.major) return a.major - b.major;
  if (a.minor !== b.minor) return a.minor - b.minor;
  if (a.patch !== b.patch) return a.patch - b.patch;
  return 0;
}

function satisfySingle(remoteVersion, range) {
  const r = String(range || '').trim();
  if (!r || r === '*' || r === 'latest') return true;
  const rem = parseSemver(remoteVersion);
  if (r.startsWith('^')) {
    const req = parseSemver(r.slice(1));
    if (cmpSemver(rem, req) < 0) return false;
    if (req.major > 0) return rem.major === req.major;
    if (req.minor > 0) return rem.major === 0 && rem.minor === req.minor;
    return rem.major === 0 && rem.minor === 0 && rem.patch === req.patch;
  }
  if (r.startsWith('~')) {
    const req = parseSemver(r.slice(1));
    return cmpSemver(rem, req) >= 0 && rem.major === req.major && rem.minor === req.minor;
  }
  if (r.startsWith('>=')) return cmpSemver(rem, parseSemver(r.slice(2))) >= 0;
  if (r.startsWith('<=')) return cmpSemver(rem, parseSemver(r.slice(2))) <= 0;
  if (r.startsWith('>')) return cmpSemver(rem, parseSemver(r.slice(1))) > 0;
  if (r.startsWith('<')) return cmpSemver(rem, parseSemver(r.slice(1))) < 0;
  const eq = r.startsWith('=') ? r.slice(1) : r;
  return cmpSemver(rem, parseSemver(eq)) === 0;
}

function satisfy(remoteVersion, requiredVersion) {
  if (!requiredVersion) return true;
  return String(requiredVersion)
    .split('||')
    .some((orPart) =>
      orPart
        .trim()
        .split(/\s+/)
        .filter(Boolean)
        .every((clause) => satisfySingle(remoteVersion, clause))
    );
}

function flattenModule(module) {
  if (
    module &&
    typeof module === 'object' &&
    module.default &&
    !('ref' in module) &&
    !('defineComponent' in module)
  ) {
    return module.default;
  }
  return module;
}

async function importShared(name, shareScope = 'default') {
  return moduleCache[name]
    ? new Promise((r) => r(moduleCache[name]))
    : (await importSharedRuntime(name, shareScope)) || importSharedLocal(name);
}

async function importSharedLocal(name) {
  if (moduleMap[name]?.import) {
    let module = await (await moduleMap[name].get())();
    module = flattenModule(module);
    moduleCache[name] = module;
    return module;
  }
  console.error(`consumer config importSharedLocal failed, ${name} not found`);
}

async function importSharedRuntime(name, shareScope = 'default') {
  let module = null;
  if (globalThis?.__federation_shared__?.[shareScope]?.[name]) {
    const conf = moduleMap[name];
    const versionList = Object.keys(globalThis.__federation_shared__[shareScope][name]);
    if (versionList.length) {
      const version = versionList[0];
      const scope = globalThis.__federation_shared__[shareScope][name][version];
      if (!conf || !conf.requiredVersion || satisfy(version, conf.requiredVersion)) {
        module = await (await scope.get())();
      }
    }
  }
  if (module) {
    const flat = flattenModule(module);
    moduleCache[name] = flat;
    return flat;
  }
}

export { importShared, importSharedLocal, importSharedRuntime };
