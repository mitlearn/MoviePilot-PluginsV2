const currentImports = {};
const exportSet = new Set(['Module', '__esModule', 'default', '_export_sfc']);

const seen = {};
const dynamicLoadingCss = (cssFilePaths, dontAppendStylesToHead, exposeItemName) => {
  const metaUrl = import.meta.url;
  if (typeof metaUrl === 'undefined' || typeof document === 'undefined') {
    return;
  }
  for (const cssFilePath of cssFilePaths) {
    const href = new URL('./' + cssFilePath, metaUrl).href;
    if (seen[href] || document.querySelector(`link[href="${href}"]`)) {
      continue;
    }
    seen[href] = true;
    const link = document.createElement('link');
    link.rel = 'stylesheet';
    link.href = href;
    document.head.appendChild(link);
  }
};

const __federation_import = (name) => {
  currentImports[name] ??= import(name);
  return currentImports[name];
};

const moduleMap = {
  './Config': () => {
    dynamicLoadingCss(['__federation_expose_Config.css'], false, './Config');
    return __federation_import('./__federation_expose_Config.js').then((module) =>
      Object.keys(module).every((item) => exportSet.has(item)) ? () => module.default : () => module
    );
  },
  './Page': () => {
    dynamicLoadingCss(['__federation_expose_AppPage.css'], false, './Page');
    return __federation_import('./__federation_expose_Page.js').then((module) =>
      Object.keys(module).every((item) => exportSet.has(item)) ? () => module.default : () => module
    );
  },
  './AppPage': () => {
    dynamicLoadingCss(['__federation_expose_AppPage.css'], false, './AppPage');
    return __federation_import('./__federation_expose_AppPage.js').then((module) =>
      Object.keys(module).every((item) => exportSet.has(item)) ? () => module.default : () => module
    );
  },
};

const get = (module) => {
  if (!moduleMap[module]) {
    return Promise.reject(new Error(`Module "${module}" does not exist in container.`));
  }
  return moduleMap[module]();
};

const init = (shareScope, initScope) => {
  globalThis.__federation_shared__ = globalThis.__federation_shared__ || {};
  if (!shareScope || typeof shareScope !== 'object') {
    return;
  }
  Object.entries(shareScope).forEach(([key, value]) => {
    if (!value || typeof value !== 'object') {
      return;
    }
    Object.entries(value).forEach(([versionKey, versionValue]) => {
      if (!versionValue || typeof versionValue !== 'object') {
        return;
      }
      const scope = versionValue.scope || 'default';
      globalThis.__federation_shared__[scope] = globalThis.__federation_shared__[scope] || {};
      const shared = globalThis.__federation_shared__[scope];
      shared[key] = shared[key] || {};
      shared[key][versionKey] = versionValue;
    });
  });
};

export { dynamicLoadingCss, get, init };
