<script setup>
import { computed } from 'vue'
import { useCopy } from '../lib/use-copy.js'
import { fieldErrorId } from '../lib/resource-required.js'

const props = defineProps({
  field: { type: String, required: true },
  errors: { type: Object, default: () => ({}) },
})
const { t } = useCopy('registry')
const id = computed(() => fieldErrorId(props.field))
</script>

<template>
  <p v-if="errors[field]" :id="id" class="field-error" role="alert">{{ t('requiredField') }}</p>
</template>
