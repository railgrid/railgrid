import { describe, expect, it } from 'vitest'
import automationSource from './Automation.vue?raw'
import scheduleFieldsSource from '../components/ScheduleFormFields.vue?raw'

describe('Automation schedule redesign', () => {
  it('uses canonical ModalDialog and ScheduleFormFields for schedule creation while keeping triggers intact', () => {
    expect(automationSource).toContain("import ModalDialog from '@portal/portalkit/ModalDialog.vue'")
    expect(automationSource).toContain("import ScheduleFormFields from '../components/ScheduleFormFields.vue'")
    expect(automationSource).toContain('v-else-if="showCreateModal && kind === \'schedule\'"')
    expect(automationSource).toContain(':teleport-to="false"')
    expect(automationSource).toContain('panel-class="agents-schedule-dialog"')
    expect(automationSource).toContain('v-else-if="kind === \'schedule\'"')
    expect(automationSource).toContain('slugifyScheduleName')
    expect(automationSource).toContain('detectLocalTimeZone')

    // Trigger flow stays intact.
    expect(automationSource).toContain('<TriggerFilterTester')
    expect(automationSource).toContain('GITHUB_EVENTS')

    // Removed raw CRD jargon & external cron lookup hint.
    expect(automationSource).not.toContain('crontab.guru')
    expect(automationSource).not.toContain('recurring (cron)')
    expect(automationSource).not.toContain('one-shot (runAt)')
    expect(automationSource).not.toContain('heartbeat (checklist)')
    expect(automationSource).not.toContain('Run at (RFC3339)')
  })

  it('implements accessible visual controls in ScheduleFormFields', () => {
    expect(automationSource).toContain(':restore-focus-on-close="false"')
    expect(automationSource).toContain("draft.type === 'wakeup' && zone && zone !== 'UTC' && !isIntlTimeZone(zone)")
    expect(automationSource).toContain('Name must include at least one letter or number.')

    expect(scheduleFieldsSource).toContain('role="radiogroup"')
    expect(scheduleFieldsSource).toContain('role="combobox"')
    expect(scheduleFieldsSource).toContain('aria-activedescendant')
    expect(scheduleFieldsSource).toContain('@click="selectTimeZone(\'UTC\')"')
    expect(scheduleFieldsSource).toContain('onBeforeUnmount')
    expect(scheduleFieldsSource).toContain('role="listbox"')
    expect(scheduleFieldsSource).toContain('role="switch"')
    expect(scheduleFieldsSource).toContain('class="k-toggle"')
    expect(scheduleFieldsSource).toContain('<FormSelect')
    expect(scheduleFieldsSource).toContain('Delivery &amp; options')
    expect(scheduleFieldsSource).toContain("editing ? 'Active' : 'Start active'")
    expect(scheduleFieldsSource).toContain('Saved as:')
    expect(scheduleFieldsSource).not.toContain('crontab.guru')
  })
})
