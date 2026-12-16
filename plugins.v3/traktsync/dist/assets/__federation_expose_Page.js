import { importShared } from './__federation_fn_import.js';
import AppPage from './__federation_expose_AppPage.js';

const { defineComponent, h } = await importShared('vue');

const TraktSyncPage = defineComponent({
  name: 'TraktSyncPage',
  props: {
    api: {
      type: Object,
      default: () => ({}),
    },
    pluginId: {
      type: String,
      default: 'TraktSync',
    },
    navKey: {
      type: String,
      default: 'main',
    },
  },
  setup(props, { attrs }) {
    return () => h(AppPage, { ...attrs, ...props });
  },
});

export { TraktSyncPage as default };
