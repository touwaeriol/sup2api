import { computed, defineComponent, h, ref, type Component } from 'vue'
import { createApiKeyForm, nativeAccountFormProps } from '@sub2api/ui'

/**
 * The account forms by component name (manifest accountTypes[].form.component).
 * `t` looks up this plugin's messages; texts are functions so they follow
 * the console's language. The Go side (ValidateCredentials) checks the same
 * rules and is final.
 */
export function forms(t: (key: string) => string): Record<string, Component> {
  const BaseForm = createApiKeyForm({
    apiKey: { placeholder: () => 'sk-ant-...', help: () => t('apiKey.help') },
    baseUrl: { presets: ['https://api.anthropic.com'], placeholder: () => t('baseUrl.placeholder'), help: () => t('baseUrl.help') },
    extra: [
      { key: 'count_tokens', kind: 'switch', label: () => t('countTokens.label'), help: () => t('countTokens.help') }
    ]
  })

  // Absent count_tokens means enabled (true) on both new and existing
  // accounts; keep an untouched absent key out of the emitted object so
  // existing accounts without the setting stay untouched until toggled.
  const AnthropicKeyForm = defineComponent({
    name: 'AnthropicKeyForm',
    props: nativeAccountFormProps,
    emits: { 'update:modelValue': (_v: Record<string, unknown>) => true },
    setup(props, { emit, expose }) {
      const inner = ref<{ validate: () => boolean | Promise<boolean> }>()
      const model = computed(() =>
        props.modelValue.count_tokens === undefined
          ? { ...props.modelValue, count_tokens: true }
          : props.modelValue
      )
      function onUpdate(next: Record<string, unknown>) {
        if (props.modelValue.count_tokens === undefined && next.count_tokens === true) {
          const { count_tokens: _, ...rest } = next
          emit('update:modelValue', rest)
          return
        }
        emit('update:modelValue', next)
      }
      expose({ validate: () => inner.value!.validate() })
      return () => h(BaseForm, { ...props, ref: inner, modelValue: model.value, 'onUpdate:modelValue': onUpdate })
    }
  })

  return { AnthropicKeyForm }
}
