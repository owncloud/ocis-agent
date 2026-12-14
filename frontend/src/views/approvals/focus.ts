import { inject, provide, ref, type InjectionKey, type Ref } from 'vue'

// The approval a link opened (the approvals route's ?approval=): the page
// provides its id, and that card highlights itself until the focus leaves
// it, so the reader sees where it landed (also after a mouse click, when
// the browser shows no focus ring for a scripted focus).
const KEY: InjectionKey<Ref<string | null>> = Symbol('ocis-agent-approval-focus')

export const provideApprovalFocus = (): Ref<string | null> => {
  const r = ref<string | null>(null)
  provide(KEY, r)
  return r
}

export const useApprovalFocus = (): Ref<string | null> => inject(KEY, null) ?? ref<string | null>(null)
