<script setup>
import { useCopy } from '../lib/use-copy.js'

const { t } = useCopy('registry')
</script>

<template>
  <span class="required-mark" aria-hidden="true">*</span>
  <span class="sr-only">{{ t('requiredMark') }}</span>
</template>
