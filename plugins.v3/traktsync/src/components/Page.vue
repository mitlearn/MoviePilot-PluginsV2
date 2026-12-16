<script setup>
import AppPage from './AppPage.vue'

const props = defineProps({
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
})
</script>

<template>
  <AppPage :api="props.api" :plugin-id="props.pluginId" :nav-key="props.navKey" />
</template>
