<script setup lang="ts">
import { providerText as t } from '../../i18n/messages/providers.ts'
import ModalDialog from '../../components/ModalDialog.vue'
import SettingHelp from '../../components/SettingHelp.vue'
import TableWrap from '../../components/TableWrap.vue'
import { formatDate } from '../../format.ts'
import type { useCleanup } from './cleanup.ts'

const props = defineProps<{ cleanup: ReturnType<typeof useCleanup> }>()
const {
  cleanupOpen, cleanupProvider, cleanupPreview, cleanupProviderGroups, cleanupLoading,
  cleanupSaving, cleanupError, refreshCleanup, closeCleanup, confirmCleanup,
} = props.cleanup
</script>

<template>
  <ModalDialog v-if="cleanupOpen" wide :title="cleanupProvider ? t('cleanupTitle', { name: cleanupProvider.name }) : t('cleanupAll')" @close="closeCleanup">
    <div class="cleanup-rule">
      <strong>{{ t('cleanupCriteria') }}</strong>
      <SettingHelp :label="t('cleanupRules')" :text="t('cleanupRulesHelp')" />
    </div>
    <p v-if="cleanupError" class="form-error" role="alert">{{ cleanupError }}</p>
    <p v-if="cleanupLoading" role="status">{{ t('checking') }}</p>
    <template v-else-if="cleanupPreview">
      <section class="summary-strip">
        <div><span>{{ t('modelsToDelete') }}</span><strong>{{ cleanupPreview.model_count }}</strong></div>
        <div><span>{{ t('linkedRoutes') }}</span><strong>{{ cleanupPreview.route_count }}</strong></div>
        <div><span>{{ t('memberships') }}</span><strong>{{ cleanupPreview.membership_count }} / {{ cleanupPreview.group_count }}</strong></div>
      </section>
      <p v-if="!cleanupPreview.items.length" class="inline-warning" role="status">{{ t('noCleanup') }}</p>
      <p v-else class="inline-warning">{{ t('cleanupImpact') }}</p>
      <TableWrap v-if="cleanupPreview.items.length">
        <table class="cleanup-table">
          <thead><tr><th>Provider</th><th>{{ t('missingModels') }}</th><th>{{ t('linkedRoutes') }}</th><th>{{ t('affected') }}</th><th>{{ t('misses') }}</th><th>{{ t('lastSeen') }}</th></tr></thead>
          <tbody v-for="group in cleanupProviderGroups" :key="group.id">
            <tr v-for="(item, index) in group.items" :key="item.id">
              <th scope="row" class="cleanup-provider"><strong>{{ group.name }}</strong><small v-if="index === 0" class="table-subline">{{ t('groupCount', { count: group.items.length }) }}</small></th>
              <td class="cleanup-name"><code>{{ item.upstream_model }}</code></td>
              <td class="cleanup-name"><code>{{ item.route_alias || t('none') }}</code></td>
              <td class="cleanup-name">{{ item.groups.map((itemGroup) => itemGroup.name).join(t('separator')) || t('none') }}</td>
              <td>{{ t('times', { count: item.missing_streak }) }}</td>
              <td>{{ formatDate(item.last_seen_at) }}</td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
    </template>
    <template #footer>
      <button class="button button--quiet" type="button" :disabled="cleanupSaving" @click="closeCleanup">{{ t('cancel') }}</button>
      <button class="button button--secondary" type="button" :disabled="cleanupLoading || cleanupSaving" @click="refreshCleanup">{{ t('refresh') }}</button>
      <button class="button button--danger" type="button" :disabled="cleanupLoading || cleanupSaving || !cleanupPreview?.items.length" @click="confirmCleanup">{{ cleanupSaving ? t('cleaning') : t('confirmCleanup', { count: cleanupPreview?.model_count ?? 0 }) }}</button>
    </template>
  </ModalDialog>
</template>

<style scoped>
.cleanup-rule { display: flex; align-items: center; gap: 6px; font-size: 14px; margin-bottom: 12px; }
.cleanup-table tbody + tbody { border-top: 2px solid var(--line-strong); }
.cleanup-table .cleanup-provider { vertical-align: top; padding-top: 16px; white-space: normal; overflow-wrap: anywhere; color: var(--ink); font-size: inherit; letter-spacing: normal; text-transform: none; }
.cleanup-table .cleanup-name { min-width: 150px; white-space: normal; overflow-wrap: anywhere; }
.cleanup-table .cleanup-name code { white-space: normal; }
.gw-cards .cleanup-provider { grid-column: 1 / -1; padding: 0; border: 0; background: transparent; }
</style>
