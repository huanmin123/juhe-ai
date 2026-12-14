<template>
  <a-config-provider :locale="zhCN" :theme="antdThemeConfig">
    <router-view v-if="$route.meta.public" />
    <AppLayout v-else />
    <ForcePasswordChangeModal />
  </a-config-provider>
</template>

<script setup lang="ts">
import zhCN from 'ant-design-vue/es/locale/zh_CN'
import dayjs from 'dayjs'
import 'dayjs/locale/zh-cn'

import { useEscapeCloseOverlay } from './composables/useEscapeCloseOverlay'
import AppLayout from './layouts/AppLayout.vue'
import ForcePasswordChangeModal from './layouts/ForcePasswordChangeModal.vue'
import { useTheme } from './theme'

useEscapeCloseOverlay()
const { antdThemeConfig } = useTheme()

dayjs.locale('zh-cn')
</script>
