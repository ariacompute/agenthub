<script setup>
// Shared attachment picker for both Playground modes. Inline files travel as
// base64 inside the A2A request (the hub caps the body at 1 MiB and one decoded
// inline file at 700 KiB); larger files are uploaded to /api/files first and
// then sent as a file URI the server resolves against the caller's own files.
import { computed, ref } from 'vue'
import { Paperclip, Upload, X } from '@lucide/vue'
import { useCopy } from '../lib/use-copy.js'
import { errorMessage } from '../lib/errors.js'
import { MAX_INLINE_ATTACHMENT_BYTES } from '../lib/api.js'
import { appendAttachmentFiles, uploadAttachments } from '../lib/attachments.js'

const props = defineProps({
  disabled: { type: Boolean, default: false },
})

const { t } = useCopy('playground')

const items = ref([])
const uploading = ref(false)
const error = ref('')

const hasInline = computed(() => items.value.some((item) => item.kind === 'file'))

function onFiles(event) {
  const picked = Array.from(event.target.files || [])
  items.value = appendAttachmentFiles(items.value, picked)
  // Flag files that cannot travel inline (700 KiB decoded) before the run, so
  // the operator can upload them instead of hitting a silent/failed send.
  if (picked.some((file) => file.size > MAX_INLINE_ATTACHMENT_BYTES)) {
    error.value = 'file_too_large'
  }
  event.target.value = ''
}

function remove(index) {
  if (props.disabled || uploading.value) return
  items.value.splice(index, 1)
  if (error.value === 'file_too_large' &&
      !items.value.some((item) => item.kind === 'file' && item.size > MAX_INLINE_ATTACHMENT_BYTES)) {
    error.value = ''
  }
}

async function uploadAll() {
  if (!hasInline.value || props.disabled || uploading.value) return
  uploading.value = true
  error.value = ''
  try {
    const result = await uploadAttachments(items.value)
    items.value = result.items
    if (result.error) error.value = result.error
  } finally {
    uploading.value = false
  }
}

function getAttachments() {
  return items.value.slice()
}

function clear() {
  items.value = []
  error.value = ''
}

defineExpose({ getAttachments, clear, uploadAll })
</script>

<template>
  <div class="attachments">
    <div class="attachment-actions">
      <label class="btn btn-ghost attach-pick" :class="{ disabled: disabled || uploading }">
        <Paperclip :size="14" />
        {{ t('actionPickFiles') }}
        <input type="file" multiple :disabled="disabled || uploading" @change="onFiles" />
      </label>
      <button
        v-if="hasInline"
        class="btn btn-ghost"
        type="button"
        :disabled="disabled || uploading"
        @click="uploadAll"
      >
        <Upload :size="14" />
        {{ uploading ? t('attachmentUploading') : t('actionUploadFiles') }}
      </button>
      <span class="muted note">{{ t('attachmentsHint') }}</span>
    </div>
    <p v-if="error" class="muted note attachment-error">{{ errorMessage(error) }}</p>
    <ul v-if="items.length" class="attachment-list" :aria-label="t('attachmentsLabel')">
      <li v-for="(item, index) in items" :key="item.key" class="attachment-item">
        <span class="attachment-name">{{ item.name }}</span>
        <span class="muted note">{{ (item.size / 1024).toFixed(1) }} KiB · {{ item.mime }}</span>
        <span v-if="item.kind === 'uri'" class="chip">{{ t('attachmentUploaded') }}</span>
        <span class="spacer"></span>
        <a v-if="item.kind === 'uri' && item.uri" class="note mono" :href="item.uri" target="_blank" rel="noopener">
          {{ item.id }}
        </a>
        <button
          class="btn btn-ghost attach-remove"
          type="button"
          :title="t('attachmentRemove')"
          :aria-label="t('attachmentRemove')"
          :disabled="disabled || uploading"
          @click="remove(index)"
        >
          <X :size="14" />
        </button>
      </li>
    </ul>
  </div>
</template>

<style scoped>
.attachments {
  margin-block-end: 12px;
}
.attachment-actions {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}
.attach-pick {
  cursor: pointer;
}
.attach-pick.disabled {
  opacity: 0.45;
  cursor: not-allowed;
}
.attach-pick input {
  display: none;
}
.attachment-error {
  margin-block-start: 8px;
}
.attachment-list {
  list-style: none;
  padding: 0;
  margin: 10px 0 0;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.attachment-item {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 10px;
  border: 1px solid var(--stroke-1);
  border-radius: var(--radius-sm);
  background: var(--bg-surface);
}
.attachment-name {
  font-size: 13px;
  word-break: break-all;
}
.attach-remove {
  min-width: 0;
  padding: 6px 8px;
}
</style>
