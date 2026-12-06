// Protocol binding of an account (DESIGN-2026-11-17-PROTOCOL-BINDING §3, §5;
// design #25 §E.1): `protocols` opens the protocols the account type declares
// (null = all), `extra_protocols` opens, for every model, protocols the type
// does not declare and a conversion serves, `model_protocols` lists the
// protocols of chosen models. Everything here is pure: the columns an account
// type offers, the per-model rules of the editor, what is saved, the checks
// and the summaries. The editor state lives in useProtocolEdit.
import type { AccountType, ConversionGrade, ModelProtocolRule, SelectableProtocol, ServedVia } from '@/api/types'

/** The entry of `model_protocols` standing for every model no other entry lists. */
export const REST = '*'

/** A count_tokens protocol follows the generation protocol of its family and is never listed on its own (§3.3). */
export const COUNT_TOKENS_FAMILY: Readonly<Record<string, string>> = {
  'anthropic.count_tokens': 'anthropic.messages',
  'gemini.count_tokens': 'gemini.generate'
}

/** One protocol the editor offers. */
export interface ProtocolColumn {
  /** The protocol id. */
  key: string
  platform: string
  /** "METHOD path" of every endpoint of the protocol the type serves, in the server's order: the column opens them all. */
  endpoints: string[]
  via: ServedVia
  grade: ConversionGrade
  /** The declared protocol a request on a converted one is sent upstream as. */
  target?: string
  /** A converted one as the server lists it: who converts, what is lost, whether the plugin suggests it. */
  conversion?: SelectableProtocol
}

/** The protocols of an account type: those it declares, and those it serves through a conversion. */
export interface ProtocolColumns {
  own: ProtocolColumn[]
  cross: ProtocolColumn[]
}

export type TypeProtocols = Pick<AccountType, 'platforms' | 'endpoints' | 'declared_protocols' | 'selectable_protocols' | 'suggested_protocols'> | null | undefined

/**
 * The protocol columns of an account type: its own are the protocols it
 * declares (declared_protocols), the others those a conversion serves
 * (selectable_protocols), each once and in the server's order, without
 * count_tokens. Whether a protocol is the type's own is a matter of the
 * protocol, not of its platform: Chat Completions is a conversion for a type
 * declaring Responses only. `endpoints` only gives a column the endpoints
 * it opens.
 */
export function protocolColumns(at: TypeProtocols): ProtocolColumns {
  const seen = new Set<string>()
  const fresh = (protocol: string) => !!protocol && !(protocol in COUNT_TOKENS_FAMILY) && !seen.has(protocol) && !!seen.add(protocol)
  const column = (protocol: string, platform: string, rest: Pick<ProtocolColumn, 'via' | 'grade' | 'target' | 'conversion'>): ProtocolColumn => {
    const served = (at?.endpoints ?? []).filter(x => x.protocol === protocol)
    return { key: protocol, platform: served[0]?.platform ?? platform, endpoints: served.map(x => `${x.method} ${x.path}`), ...rest }
  }
  const own = (at?.declared_protocols ?? []).filter(d => fresh(d.protocol)).map(d => column(d.protocol, d.protocol.split('.')[0], { via: 'native', grade: 'native' }))
  const cross = (at?.selectable_protocols ?? []).filter(s => fresh(s.protocol)).map(s => column(s.protocol, s.family, { via: 'converted', grade: s.grade, target: s.target_protocol, conversion: s }))
  return { own, cross }
}

export const allColumns = (c: ProtocolColumns) => [...c.own, ...c.cross]
/** The own column a converted one is sent upstream as (its exit in the flow): its target, when the type declares it. */
export const exitOf = (c: ProtocolColumns, converted: ProtocolColumn) => c.own.find(x => x.key === converted.target)
const idsOf = (columns: ProtocolColumn[]) => columns.map(c => c.key)

/** Whether two account types offer the same protocols, own and converted. */
export function sameProtocolColumns(a: TypeProtocols, b: TypeProtocols): boolean {
  const key = (t: TypeProtocols) => allColumns(protocolColumns(t)).map(c => `${c.via}:${c.key}`).join(',')
  return key(a) === key(b)
}

/** Whether the ids (null: every protocol) hold the column. */
export const holds = (ids: readonly string[] | null, c: ProtocolColumn) => ids === null || ids.includes(c.key)

/** The ids with the column switched. */
export function toggleColumn(ids: readonly string[], c: ProtocolColumn): string[] {
  return holds(ids, c) ? ids.filter(id => id !== c.key) : [...ids, c.key]
}

/** The own columns the account opens. */
export const openColumns = (c: ProtocolColumns, protocols: readonly string[] | null) => c.own.filter(x => holds(protocols, x))

/** The own protocols every account opens, from their `protocols` (null or absent: all of them); null when every one opens all. */
export function sharedOwnProtocols(lists: ReadonlyArray<readonly string[] | null | undefined>): string[] | null {
  const chosen = lists.filter((l): l is readonly string[] => Array.isArray(l))
  return chosen.length ? chosen[0].filter(id => chosen.every(l => l.includes(id))) : null
}

/** The protocols of a model without a rule: the own protocols the account opens and the extra ones it ticked. */
export function defaultProtocols(c: ProtocolColumns, protocols: readonly string[] | null, extra: readonly string[] = []): string[] {
  const own = idsOf(c.own)
  return [...(protocols === null ? own : own.filter(id => protocols.includes(id))), ...idsOf(c.cross).filter(id => extra.includes(id))]
}

// ---------------------------------------------------------------- extra protocols

/** The extra protocols a new account starts with: those the plugin suggests that a conversion serves now. */
export function suggestedExtras(at: TypeProtocols): string[] {
  const suggested = at?.suggested_protocols ?? []
  return idsOf(protocolColumns(at).cross).filter(id => suggested.includes(id))
}

/**
 * The ticked extra protocols no conversion serves now (their converter is
 * gone): they have no row, stay on the account and work again when the
 * converter is back.
 */
export function staleExtras(extra: readonly string[], c: ProtocolColumns): string[] {
  const cross = idsOf(c.cross)
  return extra.filter(id => !cross.includes(id))
}

// ---------------------------------------------------------------- rules: model -> protocols

/** The protocols of each model with a rule (REST for the other models); a model without an entry is served by default. */
export type ModelRules = Record<string, string[]>

/** Rules by model, from the saved entries; a model listed twice keeps its first entry. */
export function rulesByModel(saved: readonly ModelProtocolRule[] | null | undefined): ModelRules {
  const out: ModelRules = {}
  for (const r of saved ?? []) {
    for (const m of r.models ?? []) if (!(m in out)) out[m] = [...(r.protocols ?? [])]
  }
  return out
}

/** Protocol ids in the order of `order`, unknown ones last by name. */
function sorted(ids: readonly string[], order: readonly string[]): string[] {
  const rank = (id: string) => (order.includes(id) ? order.indexOf(id) : order.length)
  return [...new Set(ids)].sort((a, b) => rank(a) - rank(b) || a.localeCompare(b))
}

/**
 * The entries of the rules: the models with the same protocols form one
 * entry, in the order they first appear; the other models (REST) are always
 * an entry of their own, last. Protocols follow the columns' order.
 */
export function modelProtocolRules(rules: ModelRules, c: ProtocolColumns): ModelProtocolRule[] {
  const order = idsOf(allColumns(c))
  const byKey = new Map<string, ModelProtocolRule>()
  for (const [model, ids] of Object.entries(rules)) {
    if (model === REST) continue
    const protocols = sorted(ids, order)
    const key = protocols.join(',')
    const entry = byKey.get(key)
    if (entry) entry.models.push(model)
    else byKey.set(key, { models: [model], protocols })
  }
  const out = [...byKey.values()]
  if (rules[REST]) out.push({ models: [REST], protocols: sorted(rules[REST], order) })
  return out
}

/** The rules without these models (back to the default). */
export function withoutModels(rules: ModelRules, models: readonly string[]): ModelRules {
  return Object.fromEntries(Object.entries(rules).filter(([m]) => !models.includes(m)))
}

// ---------------------------------------------------------------- cards of the list view

/**
 * An entry while it is edited in the list view. A card keeps its identity
 * (`id`) whatever its models and protocols become: two cards given the same
 * protocols stay two cards, and are one entry only in what is saved
 * (modelProtocolRules).
 */
export interface RuleCard extends ModelProtocolRule {
  id: number
}

const isRestCard = (c: ModelProtocolRule) => c.models[0] === REST

/** The cards of the rules: one per entry, numbered from `nextId`. */
export function ruleCards(rules: ModelRules, c: ProtocolColumns, nextId = 1): RuleCard[] {
  return modelProtocolRules(rules, c).map((e, i) => ({ ...e, id: nextId + i }))
}

/** The rules the cards stand for. */
export function cardRules(cards: readonly ModelProtocolRule[]): ModelRules {
  return Object.fromEntries(cards.flatMap(c => c.models.map(m => [m, [...c.protocols]])))
}

/**
 * The cards with card `id` holding `models`: a model is in one card only, so
 * the others lose those it takes, and a card left without a model goes.
 */
export function withCardModels(cards: readonly RuleCard[], id: number, models: readonly string[]): RuleCard[] {
  const kept = models.filter(m => m !== REST)
  return cards.map(c => ({ ...c, models: c.id === id ? kept : c.models.filter(m => !kept.includes(m)) })).filter(c => c.models.length)
}

/** The cards with a new one for `models` (taken out of the cards they were in), before the card of the other models. */
export function withNewCard(cards: readonly RuleCard[], models: readonly string[], protocols: readonly string[]): RuleCard[] {
  const fresh: RuleCard = { id: Math.max(0, ...cards.map(c => c.id)) + 1, models: [...models], protocols: [...protocols] }
  const others = cards.map(c => ({ ...c, models: c.models.filter(m => !models.includes(m)) })).filter(c => c.models.length)
  return isRestCard(fresh) ? [...others, fresh] : [...others.filter(c => !isRestCard(c)), fresh, ...others.filter(isRestCard)]
}

// ---------------------------------------------------------------- what is edited and saved

/** The three account fields. */
export interface ProtocolBinding {
  protocols: string[] | null
  extra_protocols: string[]
  model_protocols: ModelProtocolRule[]
}

const sameList = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x, i) => x === b[i])

/** Whether two values of `protocols` open the same protocols. */
export function sameProtocols(a: readonly string[] | null | undefined, b: readonly string[] | null | undefined): boolean {
  if (a == null || b == null) return a == null && b == null
  return sameList([...a].sort(), [...b].sort())
}

/** Whether two values of `model_protocols` give every model the same protocols. */
export function sameModelProtocols(a: readonly ModelProtocolRule[] | null | undefined, b: readonly ModelProtocolRule[] | null | undefined): boolean {
  const x = rulesByModel(a)
  const y = rulesByModel(b)
  const models = Object.keys(x)
  return models.length === Object.keys(y).length && models.every(m => m in y && sameProtocols(x[m], y[m]))
}

// ---------------------------------------------------------------- checks and summaries

type IssueCode = 'empty_rule' | 'no_protocol' | 'closed_protocol' | 'unknown_protocol' | 'rest_conversion'

/** A finding of the editor: errors block saving, warnings and notes do not. */
export interface BindingIssue {
  level: 'error' | 'warning' | 'info'
  code: IssueCode
  /** The model of the rule (REST for the other models). */
  model?: string
  /** The column the finding is about. */
  column?: ProtocolColumn
  /** A protocol id no column has. */
  protocol?: string
}

/** Errors first, notes last. */
const LEVELS: BindingIssue['level'][] = ['error', 'warning', 'info']

/** The columns the ids hold. */
const columnsOf = (columns: ProtocolColumn[], ids: readonly string[]) => columns.filter(c => holds(ids, c))

/** Whether a rule turns a conversion on. */
const converts = (c: ProtocolColumns, ids: readonly string[]) => columnsOf(c.cross, ids).length > 0

/**
 * The ids of `protocols` the type does not declare (its endpoint is gone, it
 * is an extra protocol, or it was written by hand): the server refuses them.
 * The declared protocols field shows them; they are no binding issue.
 */
export function unknownOwnProtocols(protocols: readonly string[] | null, c: ProtocolColumns): string[] {
  const own = idsOf(c.own)
  return (protocols ?? []).filter(id => !own.includes(id))
}

/**
 * Checks the binding (design §3.1, §3.2, §5.1; #25 §E.1): a rule without
 * protocols and an account that serves nothing (no declared protocol open,
 * no extra one, no rule with a conversion) are errors; an own protocol the
 * account does not open, a protocol the type cannot serve (in a rule) and a
 * conversion for every other model are warnings.
 */
export function bindingIssues(protocols: readonly string[] | null, rules: ModelRules, c: ProtocolColumns, extra: readonly string[] = []): BindingIssue[] {
  const out: BindingIssue[] = []
  const known = new Set(idsOf(allColumns(c)))
  const open = openColumns(c, protocols)
  for (const [model, ids] of Object.entries(rules)) {
    if (!ids.length) out.push({ level: 'error', code: 'empty_rule', model })
    for (const column of columnsOf(c.own, ids)) if (!open.includes(column)) out.push({ level: 'warning', code: 'closed_protocol', model, column })
    for (const protocol of ids) if (!known.has(protocol)) out.push({ level: 'warning', code: 'unknown_protocol', model, protocol })
    if (model === REST && converts(c, ids)) out.push({ level: 'warning', code: 'rest_conversion', model })
  }
  if (protocols !== null && !open.length && !extra.length && !Object.values(rules).some(ids => converts(c, ids))) out.push({ level: 'error', code: 'no_protocol' })
  return out.sort((a, b) => LEVELS.indexOf(a.level) - LEVELS.indexOf(b.level))
}

/** Figures of the section summary: declared protocols open / offered, extra protocols ticked, models with a rule. */
export function bindingSummary(protocols: readonly string[] | null, rules: ModelRules, c: ProtocolColumns, extra: readonly string[] = []) {
  return {
    open: openColumns(c, protocols).length,
    total: c.own.length,
    extra: columnsOf(c.cross, extra).length + staleExtras(extra, c).length,
    limited: Object.keys(rules).length
  }
}

/** Whether a request may be converted on this account: an extra protocol, or a model with a conversion. */
export function conversionInUse(rules: ModelRules, c: ProtocolColumns, extra: readonly string[] = []): boolean {
  return extra.length > 0 || Object.values(rules).some(ids => converts(c, ids))
}
