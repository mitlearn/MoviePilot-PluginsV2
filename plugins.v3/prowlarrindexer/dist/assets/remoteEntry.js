const currentImports = {};
const exportSet = new Set(['Module', '__esModule', 'default', '_export_sfc']);
let moduleMap = {
  './Config': () => {
    dynamicLoadingCss(['__federation_expose_Config.css'], false, './Config');
    return __federation_import('./__federation_expose_Config.js').then((module) =>
      Object.keys(module).every((item) => exportSet.has(item))
        ? () => module.default
        : () => module
    );
  },
  './Page': () => {
    dynamicLoadingCss(['__federation_expose_Page.css'], false, './Page');
    return __federation_import('./__federation_expose_Page.js').then((module) =>
      Object.keys(module).every((item) => exportSet.has(item))
        ? () => module.default
        : () => module
    );
  },
};
const seen = {};
const dynamicLoadingCss = (cssFilePaths, dontAppendStylesToHead, exposeItemName) => {
  const metaUrl = import.meta.url;
  if (typeof metaUrl === 'undefined') {
    console.warn('The remote style takes effect only when the build.target option is higher than "es2020".');
    return;
  }
  const curUrl = metaUrl.substring(0, metaUrl.lastIndexOf('/'));
  const base = '/';
  const assetsDir = 'assets';
  cssFilePaths.forEach((cssFilePath) => {
    let href = '';
    const baseUrl = curUrl || base + assetsDir;
    if (cssFilePath.startsWith('http://') || cssFilePath.startsWith('https://')) {
      href = cssFilePath;
    } else {
      href = `${baseUrl}/${cssFilePath}`;
    }
    if (href in seen) return;
    seen[href] = true;
    if (dontAppendStylesToHead) return;
    const element = document.createElement('link');
    element.rel = 'stylesheet';
    element.href = href;
    document.head.appendChild(element);
  });
};
async function __federation_import(name) {
  currentImports[name] ??= import(name);
  return currentImports[name];
}
const get = (module) => {
  if (!moduleMap[module]) throw new Error(`Can not find remote module ${module}`);
  return moduleMap[module]();
};
const init = (shareScope) => {
  globalThis.__federation_shared__ = globalThis.__federation_shared__ || {};
  Object.entries(shareScope).forEach(([key, value]) => {
    const versionKey = Object.keys(value)[0];
    const versionValue = Object.values(value)[0];
    const scope = versionValue.scope || 'default';
    globalThis.__federation_shared__[scope] = globalThis.__federation_shared__[scope] || {};
    const shared = globalThis.__federation_shared__[scope];
    (shared[key] = shared[key] || {})[versionKey] = versionValue;
  });
};
export { dynamicLoadingCss, get, init };
