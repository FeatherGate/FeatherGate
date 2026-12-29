<script setup lang="ts">
import { settingsText as t } from '../../i18n/messages/settings.ts'
import { running } from '../../providerWork'
import SettingsIcon from './SettingsIcon.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import ImportSettingsDiff from './ImportSettingsDiff.vue'
import type { ConfigTransfer } from './transfer.ts'

const props = defineProps<{ transfer: ConfigTransfer; saving: boolean }>()
const { importFile, preview, previewing, decisions, exportConfig, selectImport, previewImport, applyImport } = props.transfer
</script>

<template>
  <section class="panel settings-section">
    <h2><SettingsIcon name="config" />{{ t('transferTitle') }}</h2>
    <p>{{ t('transferHelp') }}</p>
    <div class="config-columns">
      <div class="config-card">
        <h3><SettingsIcon name="export" />{{ t('exportJSON') }}<SettingHelp :label="t('exportJSON')" :text="t('exportHelp')" /></h3>
        <p>{{ t('exportSummary') }}</p>
        <button class="button button--secondary" type="button" @click="exportConfig">{{ t('download') }}</button>
      </div>
      <div class="config-card">
        <h3><SettingsIcon name="import" />{{ t('importJSON') }}<SettingHelp :label="t('importJSON')" :text="t('importHelp')" /></h3>
        <p>{{ t('importSummary') }}</p>
        <label class="file-button">{{ t('chooseFile') }}<input type="file" accept="application/json,.json" @change="selectImport" /></label>
        <small v-if="importFile">{{ t('selected', { file: importFile.name }) }}</small>
        <button class="button button--primary" type="button" :disabled="!importFile || previewing" @click="previewImport">{{ previewing ? t('previewing') : t('preview') }}</button>
      </div>
    </div>
    <div v-if="preview" class="import-preview">
      <header>
        <h3>{{ t('changes') }}</h3>
        <span>{{ t('counts', { added: preview.additions.length, modified: preview.modifications.length, conflicts: preview.conflicts.length }) }}<template v-if="preview.settings.length"> · {{ t('settingsCount', { count: preview.settings.length }) }}</template></span>
      </header>
      <ImportSettingsDiff :changes="preview.settings" />
      <section v-if="preview.additions.length">
        <h4>{{ t('additions') }}</h4>
        <ul><li v-for="item in preview.additions" :key="item.id"><strong>{{ item.kind }} · {{ item.name }}</strong><span>{{ item.summary }}</span></li></ul>
      </section>
      <section v-if="preview.modifications.length">
        <h4>{{ t('modifications') }}</h4>
        <ul><li v-for="item in preview.modifications" :key="item.id"><strong>{{ item.kind }} · {{ item.name }}</strong><span>{{ item.summary }}</span></li></ul>
      </section>
      <section v-if="preview.conflicts.length">
        <h4>{{ t('conflicts') }}</h4>
        <div class="conflict-list">
          <article v-for="item in preview.conflicts" :key="item.id">
            <strong>{{ item.kind }} · {{ item.name }}</strong>
            <p>{{ item.summary }}</p>
            <div class="segmented">
              <label><input v-model="decisions[item.id]" type="radio" value="current" />{{ t('keepCurrent') }}</label>
              <label><input v-model="decisions[item.id]" type="radio" value="incoming" />{{ t('useIncoming') }}</label>
            </div>
          </article>
        </div>
      </section>
      <div class="form-actions">
        <button class="button button--quiet" type="button" @click="preview = null">{{ t('cancelPreview') }}</button>
        <button class="button button--primary" type="button" :disabled="saving || running.size > 0" @click="applyImport">{{ t('apply') }}</button>
      </div>
    </div>
  </section>
</template>
