const buildIdentifier = "[0-9A-Za-z-]+";
const build = `(?:\\+(${buildIdentifier}(?:\\.${buildIdentifier})*))`;
const numericIdentifier = "0|[1-9]\\d*";
const numericIdentifierLoose = "[0-9]+";
const nonNumericIdentifier = "\\d*[a-zA-Z-][a-zA-Z0-9-]*";
const preReleaseIdentifierLoose = `(?:${numericIdentifierLoose}|${nonNumericIdentifier})`;
const preReleaseLoose = `(?:-?(${preReleaseIdentifierLoose}(?:\\.${preReleaseIdentifierLoose})*))`;
const preReleaseIdentifier = `(?:${numericIdentifier}|${nonNumericIdentifier})`;
const preRelease = `(?:-(${preReleaseIdentifier}(?:\\.${preReleaseIdentifier})*))`;
const xRangeIdentifier = `${numericIdentifier}|x|X|\\*`;
const xRangePlain = `[v=\\s]*(${xRangeIdentifier})(?:\\.(${xRangeIdentifier})(?:\\.(${xRangeIdentifier})(?:${preRelease})?${build}?)?)?`;
const hyphenRange = `^\\s*(${xRangePlain})\\s+-\\s+(${xRangePlain})\\s*$`;
const mainVersionLoose = `(${numericIdentifierLoose})\\.(${numericIdentifierLoose})\\.(${numericIdentifierLoose})`;
const loosePlain = `[v=\\s]*${mainVersionLoose}${preReleaseLoose}?${build}?`;
const gtlt = "((?:<|>)?=?)";
const comparatorTrim = `(\\s*)${gtlt}\\s*(${loosePlain}|${xRangePlain})`;
const loneTilde = "(?:~>?)";
const tildeTrim = `(\\s*)${loneTilde}\\s+`;
const loneCaret = "(?:\\^)";
const caretTrim = `(\\s*)${loneCaret}\\s+`;
const star = "(<|>)?=?\\s*\\*";
const caret = `^${loneCaret}${xRangePlain}$`;
const mainVersion = `(${numericIdentifier})\\.(${numericIdentifier})\\.(${numericIdentifier})`;
const fullPlain = `v?${mainVersion}${preRelease}?${build}?`;
const tilde = `^${loneTilde}${xRangePlain}$`;
const xRange = `^${gtlt}\\s*${xRangePlain}$`;
const comparator = `^${gtlt}\\s*(${fullPlain})$|^$`;
const gte0 = "^\\s*>=\\s*0.0.0\\s*$";
function parseRegex(source) { return new RegExp(source); }
function isXVersion(version) { return !version || version.toLowerCase() === "x" || version === "*"; }
function pipe(...fns) { return (x) => fns.reduce((v, f) => f(v), x); }
function extractComparator(comparatorString) { return comparatorString.match(parseRegex(comparator)); }
function combineVersion(major, minor, patch, preRelease2) { const mainVersion2 = `${major}.${minor}.${patch}`; return preRelease2 ? `${mainVersion2}-${preRelease2}` : mainVersion2; }
function parseHyphen(range) {
  return range.replace(parseRegex(hyphenRange), (_range, from, fromMajor, fromMinor, fromPatch, _fromPreRelease, _fromBuild, to, toMajor, toMinor, toPatch, toPreRelease) => {
    if (isXVersion(fromMajor)) from = "";
    else if (isXVersion(fromMinor)) from = `>=${fromMajor}.0.0`;
    else if (isXVersion(fromPatch)) from = `>=${fromMajor}.${fromMinor}.0`;
    else from = `>=${from}`;
    if (isXVersion(toMajor)) to = "";
    else if (isXVersion(toMinor)) to = `<${+toMajor + 1}.0.0-0`;
    else if (isXVersion(toPatch)) to = `<${toMajor}.${+toMinor + 1}.0-0`;
    else if (toPreRelease) to = `<=${toMajor}.${toMinor}.${toPatch}-${toPreRelease}`;
    else to = `<=${to}`;
    return `${from} ${to}`.trim();
  });
}
function parseComparatorTrim(range) { return range.replace(parseRegex(comparatorTrim), "$1$2$3"); }
function parseTildeTrim(range) { return range.replace(parseRegex(tildeTrim), "$1~"); }
function parseCaretTrim(range) { return range.replace(parseRegex(caretTrim), "$1^"); }
function parseCarets(range) {
  return range.trim().split(/\s+/).map((rangeVersion) => rangeVersion.replace(parseRegex(caret), (_, major, minor, patch, preRelease2) => {
    if (isXVersion(major)) return "";
    if (isXVersion(minor)) return `>=${major}.0.0 <${+major + 1}.0.0-0`;
    if (isXVersion(patch)) return major === "0" ? `>=${major}.${minor}.0 <${major}.${+minor + 1}.0-0` : `>=${major}.${minor}.0 <${+major + 1}.0.0-0`;
    if (preRelease2) return major === "0" ? (minor === "0" ? `>=${major}.${minor}.${patch}-${preRelease2} <${major}.${minor}.${+patch + 1}-0` : `>=${major}.${minor}.${patch}-${preRelease2} <${major}.${+minor + 1}.0-0`) : `>=${major}.${minor}.${patch}-${preRelease2} <${+major + 1}.0.0-0`;
    if (major === "0") return minor === "0" ? `>=${major}.${minor}.${patch} <${major}.${minor}.${+patch + 1}-0` : `>=${major}.${minor}.${patch} <${major}.${+minor + 1}.0-0`;
    return `>=${major}.${minor}.${patch} <${+major + 1}.0.0-0`;
  })).join(" ");
}
function parseTildes(range) {
  return range.trim().split(/\s+/).map((rangeVersion) => rangeVersion.replace(parseRegex(tilde), (_, major, minor, patch, preRelease2) => {
    if (isXVersion(major)) return "";
    if (isXVersion(minor)) return `>=${major}.0.0 <${+major + 1}.0.0-0`;
    if (isXVersion(patch)) return `>=${major}.${minor}.0 <${major}.${+minor + 1}.0-0`;
    if (preRelease2) return `>=${major}.${minor}.${patch}-${preRelease2} <${major}.${+minor + 1}.0-0`;
    return `>=${major}.${minor}.${patch} <${major}.${+minor + 1}.0-0`;
  })).join(" ");
}
function parseXRanges(range) {
  return range.split(/\s+/).map((rangeVersion) => rangeVersion.trim().replace(parseRegex(xRange), (ret, gtlt2, major, minor, patch, preRelease2) => {
    const isXMajor = isXVersion(major); const isXMinor = isXMajor || isXVersion(minor); const isXPatch = isXMinor || isXVersion(patch);
    if (gtlt2 === "=" && isXPatch) gtlt2 = "";
    preRelease2 = "";
    if (isXMajor) return (gtlt2 === ">" || gtlt2 === "<") ? "<0.0.0-0" : "*";
    if (gtlt2 && isXPatch) {
      if (isXMinor) minor = 0;
      patch = 0;
      if (gtlt2 === ">") { gtlt2 = ">="; if (isXMinor) { major = +major + 1; minor = 0; patch = 0; } else { minor = +minor + 1; patch = 0; } }
      else if (gtlt2 === "<=") { gtlt2 = "<"; if (isXMinor) major = +major + 1; else minor = +minor + 1; }
      if (gtlt2 === "<") preRelease2 = "-0";
      return `${gtlt2 + major}.${minor}.${patch}${preRelease2}`;
    }
    if (isXMinor) return `>=${major}.0.0 <${+major + 1}.0.0-0`;
    if (isXPatch) return `>=${major}.${minor}.0 <${major}.${+minor + 1}.0-0`;
    return ret;
  })).join(" ");
}
function parseStar(range) { return range.trim().replace(parseRegex(star), ""); }
function parseGTE0(comparatorString) { return comparatorString.trim().replace(parseRegex(gte0), ""); }
function compareAtom(rangeAtom, versionAtom) { rangeAtom = +rangeAtom || rangeAtom; versionAtom = +versionAtom || versionAtom; return rangeAtom > versionAtom ? 1 : (rangeAtom === versionAtom ? 0 : -1); }
function comparePreRelease(rangeAtom, versionAtom) {
  const { preRelease: r } = rangeAtom, { preRelease: v } = versionAtom;
  if (r === void 0 && !!v) return 1; if (!!r && v === void 0) return -1; if (r === void 0 && v === void 0) return 0;
  for (let i = 0, n = r.length; i <= n; i++) {
    if (r[i] === v[i]) continue;
    if (r[i] === void 0 && v[i] === void 0) return 0;
    if (!r[i]) return 1; if (!v[i]) return -1;
    return compareAtom(r[i], v[i]);
  }
  return 0;
}
function compareVersion(rangeAtom, versionAtom) { return compareAtom(rangeAtom.major, versionAtom.major) || compareAtom(rangeAtom.minor, versionAtom.minor) || compareAtom(rangeAtom.patch, versionAtom.patch) || comparePreRelease(rangeAtom, versionAtom); }
function eq(a, b) { return a.version === b.version; }
function compare(a, b) {
  switch (a.operator) { case "": case "=": return eq(a, b); case ">": return compareVersion(a, b) < 0; case ">=": return eq(a, b) || compareVersion(a, b) < 0; case "<": return compareVersion(a, b) > 0; case "<=": return eq(a, b) || compareVersion(a, b) > 0; case void 0: return true; default: return false; }
}
function parseComparatorString(range) { return pipe(parseCarets, parseTildes, parseXRanges, parseStar)(range); }
function parseRange(range) { return pipe(parseHyphen, parseComparatorTrim, parseTildeTrim, parseCaretTrim)(range.trim()).split(/\s+/).join(" "); }
function satisfy(version, range) {
  if (!version) return false;
  const comparators = parseRange(range).split(" ").map(parseComparatorString).join(" ").split(/\s+/).map(parseGTE0);
  const ev = extractComparator(version); if (!ev) return false;
  const vAtom = { version: combineVersion(ev[3], ev[4], ev[5], ev[6]), major: ev[3], minor: ev[4], patch: ev[5], preRelease: ev[6] == null ? void 0 : ev[6].split(".") };
  for (const c of comparators) {
    const ec = extractComparator(c); if (!ec) return false;
    const rAtom = { operator: ec[2], version: combineVersion(ec[3], ec[4], ec[5], ec[6]), major: ec[3], minor: ec[4], patch: ec[5], preRelease: ec[6] == null ? void 0 : ec[6].split(".") };
    if (!compare(rAtom, vAtom)) return false;
  }
  return true;
}
const moduleMap = {};
const moduleCache = Object.create(null);
async function importShared(name, shareScope = 'default') { return moduleCache[name] ? new Promise((r) => r(moduleCache[name])) : (await getSharedFromRuntime(name, shareScope)) || getSharedFromLocal(name); }
async function getSharedFromRuntime(name, shareScope) {
  let module = null;
  if (globalThis?.__federation_shared__?.[shareScope]?.[name]) {
    const versionObj = globalThis.__federation_shared__[shareScope][name];
    const requiredVersion = moduleMap[name]?.requiredVersion;
    if (requiredVersion) {
      const vk = Object.keys(versionObj).find((v) => satisfy(v, requiredVersion));
      if (vk) module = await (await versionObj[vk].get())();
    } else {
      const vk = Object.keys(versionObj)[0];
      module = await (await versionObj[vk].get())();
    }
  }
  if (module) return flattenModule(module, name);
}
async function getSharedFromLocal(name) { if (moduleMap[name]?.import) { return flattenModule(await (await moduleMap[name].get())(), name); } }
function flattenModule(module, name) {
  if (typeof module.default === 'function') {
    Object.keys(module).forEach((k) => { if (k !== 'default') module.default[k] = module[k]; });
    moduleCache[name] = module.default; return module.default;
  }
  if (module.default) module = Object.assign({}, module.default, module);
  moduleCache[name] = module; return module;
}
export { importShared, getSharedFromLocal as importSharedLocal, getSharedFromRuntime as importSharedRuntime };
