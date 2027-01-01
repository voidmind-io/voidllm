import { Fragment, useEffect, useId, useMemo, useRef, useState } from 'react'
import { isPatternName, patternPrefix, validateConcreteId } from '../lib/modelPattern'
import { useQuery } from '@tanstack/react-query'
import { Link } from 'react-router-dom'
import { useMe } from '../hooks/useMe'
import { PageHeader } from '../components/ui/PageHeader'
import { Button } from '../components/ui/Button'
import { Input } from '../components/ui/Input'
import { Textarea } from '../components/ui/Textarea'
import { Select } from '../components/ui/Select'
import type { SelectOption } from '../components/ui/Select'
import { Toggle } from '../components/ui/Toggle'
import { Badge } from '../components/ui/Badge'
import { PiiPreview } from '../components/features/PiiPreview'
import TabSwitcher from '../components/ui/TabSwitcher'
import apiClient from '../api/client'
import { requestToken, sessionToken } from '../lib/session'
import { cn } from '../lib/utils'
import { localId } from '../lib/localId'
import {
  ACCEPTED_ATTACHMENT_TYPES,
  MAX_ATTACHMENTS_PER_MESSAGE,
  MAX_REQUEST_BYTES,
  REQUEST_TOO_LARGE_MESSAGE,
  AttachmentError,
  buildContent,
  checkFile,
  formatBytes,
  prepareAttachment,
  requestBodySize,
} from '../lib/attachments'
import type { Attachment } from '../lib/attachments'
import {
  PII_PREVIEW_ENDPOINT,
  PII_PREVIEW_STORAGE_KEY,
} from '../lib/piiPreview'
import { PII_PREVIEW_RATE_LIMITED, credentialFingerprint, effectiveCoverage, piiBadgeFor, piiInfoLine, piiPartialText } from '../lib/piiPreview'
import type {
  PiiPreviewCoverage,
  PiiPreviewError,
  PiiPreviewReason,
  PiiPreviewResponse,
  PiiReplacement,
} from '../lib/piiPreview'

interface AvailableModel {
  name: string
  type: string
  pattern?: boolean
  /** Concrete ids for pattern entries, newest first. */
  examples?: string[]
}

interface AvailableModelsResponse {
  models: AvailableModel[]
}

interface ChatMessage {
  id: string
  role: 'user' | 'assistant'
  content: string
  // In-memory only - never persisted to any storage.
  attachments?: Attachment[]
}

type PreviewEntry =
  | {
      kind: 'ok'
      model: string
      credential: string
      applies: boolean
      reason: PiiPreviewReason
      coverage: PiiPreviewCoverage
      unfilteredTargets: number
      text: string
      replacements: PiiReplacement[]
      truncated: boolean
    }
  | { kind: 'error'; model: string; credential: string; error: PiiPreviewError }

interface UsageInfo {
  prompt_tokens: number
  completion_tokens: number
  total_tokens: number
  duration: number
}

interface EmbedResult {
  dimensions: number
  vector: number[]
}

const MAX_MESSAGES = 50
const DEFAULT_TEMPERATURE = 0.7
const MAX_TOKENS_ERROR = 'Enter a whole number greater than 0, or leave empty.'

// Same-origin tunnel routes (authenticated, mounted on the admin app in both
// single-port and dual-port mode) - never call /v1/* directly from the UI,
// since /v1/* is only mounted on the proxy app and is unreachable from the
// admin origin when the two are split across ports.
const CHAT_ENDPOINT = '/api/v1/playground/chat/completions'
const EMBEDDINGS_ENDPOINT = '/api/v1/playground/embeddings'

const typeLabels: Record<string, string> = {
  chat: 'Chat',
  completion: 'Completion',
  embedding: 'Embedding',
}
const supportedTypes = ['chat', 'completion', 'embedding']

// ---------------------------------------------------------------------------
// Simple markdown renderer: splits on ``` code fences, no external library
// ---------------------------------------------------------------------------
function AssistantMessageContent({ content }: { content: string }) {
  if (!content) {
    // Typing indicator while empty assistant message awaits first delta
    return (
      <div className="flex gap-1 items-center py-0.5">
        <span
          className="w-2 h-2 rounded-full bg-accent animate-bounce"
          style={{ animationDelay: '0ms' }}
        />
        <span
          className="w-2 h-2 rounded-full bg-accent animate-bounce"
          style={{ animationDelay: '150ms' }}
        />
        <span
          className="w-2 h-2 rounded-full bg-accent animate-bounce"
          style={{ animationDelay: '300ms' }}
        />
      </div>
    )
  }

  // Split on triple-backtick fences (optionally with language hint)
  const parts = content.split(/(```[\s\S]*?```)/g)

  return (
    <div className="space-y-2">
      {parts.map((part, idx) => {
        if (part.startsWith('```')) {
          // Strip leading ``` + optional language tag and trailing ```
          const inner = part.replace(/^```[^\n]*\n?/, '').replace(/```$/, '')
          return (
            <pre
              key={idx}
              className="bg-bg-primary rounded-lg p-4 font-mono text-xs border border-border overflow-x-auto leading-relaxed"
            >
              {inner}
            </pre>
          )
        }
        return part ? (
          <p key={idx} className="whitespace-pre-wrap leading-relaxed">
            {part}
          </p>
        ) : null
      })}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Attachment display: PDF icon, chips (composer) and thumbnails (bubbles)
// ---------------------------------------------------------------------------
function PdfIcon() {
  return (
    <svg
      className="h-4 w-4 shrink-0 text-error"
      fill="none"
      viewBox="0 0 24 24"
      stroke="currentColor"
      strokeWidth={1.75}
      aria-hidden="true"
    >
      <path
        strokeLinecap="round"
        strokeLinejoin="round"
        d="M19.5 14.25v-2.625a3.375 3.375 0 00-3.375-3.375h-1.5A1.125 1.125 0 0113.5 7.125v-1.5a3.375 3.375 0 00-3.375-3.375H8.25m2.25 0H5.625c-.621 0-1.125.504-1.125 1.125v17.25c0 .621.504 1.125 1.125 1.125h12.75c.621 0 1.125-.504 1.125-1.125V11.25a9 9 0 00-9-9z"
      />
    </svg>
  )
}

function AttachmentChip({ attachment, onRemove }: { attachment: Attachment; onRemove: () => void }) {
  return (
    <div className="flex items-center gap-2 rounded-lg border border-border bg-bg-secondary pl-1.5 pr-1 py-1 max-w-[220px]">
      {attachment.kind === 'image' ? (
        <img src={attachment.dataUrl} alt="" className="h-8 w-8 rounded object-cover shrink-0" />
      ) : (
        <PdfIcon />
      )}
      <div className="min-w-0">
        <p className="truncate text-xs text-text-primary">{attachment.name}</p>
        <p className="text-[10px] text-text-tertiary">{formatBytes(attachment.size)}</p>
      </div>
      <button
        type="button"
        onClick={onRemove}
        aria-label={`Remove ${attachment.name}`}
        className="shrink-0 rounded p-1 text-text-tertiary hover:text-text-primary hover:bg-bg-tertiary focus:outline-none focus:ring-2 focus:ring-accent"
      >
        <svg className="h-3 w-3" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2.5} aria-hidden="true">
          <path strokeLinecap="round" strokeLinejoin="round" d="M6 18L18 6M6 6l12 12" />
        </svg>
      </button>
    </div>
  )
}

function MessageAttachments({ attachments }: { attachments: Attachment[] }) {
  return (
    <div className="flex flex-wrap gap-2 mb-2">
      {attachments.map((a) =>
        a.kind === 'image' ? (
          <img
            key={a.id}
            src={a.dataUrl}
            alt={a.name}
            className="max-h-40 max-w-full rounded-lg border border-border object-contain"
          />
        ) : (
          <div
            key={a.id}
            className="flex items-center gap-2 rounded-lg border border-border bg-bg-secondary px-2.5 py-1.5"
          >
            <PdfIcon />
            <span className="text-xs text-text-primary truncate max-w-[180px]">{a.name}</span>
            <span className="text-[10px] text-text-tertiary">{formatBytes(a.size)}</span>
          </div>
        ),
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Label used above controls in the config panel
// ---------------------------------------------------------------------------
function ConfigLabel({ htmlFor, children }: { htmlFor?: string; children: React.ReactNode }) {
  return (
    <label
      htmlFor={htmlFor}
      className="block text-[10px] font-medium tracking-widest uppercase text-text-tertiary mb-1.5"
    >
      {children}
    </label>
  )
}

const PII_DETECTOR_LICENSE_REQUIRED = 'pii_detector_license_required'
const PII_DETECTOR_LICENSE_TEXT = 'PII detection is missing an Enterprise license, nothing was sent to the provider'

function LicensePageLink() {
  return (
    <Link to="/license" className="text-accent underline hover:no-underline">
      Open the license page
    </Link>
  )
}

interface PreviewBlockProps {
  entry: PreviewEntry
  chatErrorCode: string | null
  isSystemAdmin: boolean
}

function PreviewBlock({ entry, chatErrorCode, isSystemAdmin }: PreviewBlockProps) {
  if (entry.kind === 'error') {
    const { error } = entry
    let text: string
    const needsLicense = error.status === 503 && chatErrorCode === PII_DETECTOR_LICENSE_REQUIRED
    if (needsLicense) {
      text = `${PII_DETECTOR_LICENSE_TEXT}.`
    } else if (error.status === 503 && chatErrorCode === 'pii_detector_unavailable') {
      text = 'PII detection unavailable, nothing was sent to the provider'
    } else if (error.code === PII_PREVIEW_RATE_LIMITED) {
      text = 'Preview paused: too many previews, try again in a minute'
    } else {
      text = `Preview unavailable: ${error.message}`
    }
    return (
      <p className="max-w-[80%] text-xs text-text-tertiary" role="status">
        {text}
        {needsLicense && isSystemAdmin && <> <LicensePageLink /></>}
      </p>
    )
  }
  const coverage = effectiveCoverage(entry)
  if (!entry.applies) {
    return (
      <p className="max-w-[80%] text-xs text-text-tertiary" role="status">
        {piiInfoLine(entry.reason)}
      </p>
    )
  }
  return (
    <PiiPreview
      text={entry.text}
      replacements={entry.replacements}
      truncated={entry.truncated}
      warning={coverage === 'partial' ? piiPartialText(entry.unfilteredTargets) : undefined}
    />
  )
}

// ---------------------------------------------------------------------------
// Build a user-facing error message from a failed fetch Response.
//
// Reads the body ONCE as text (res.json() would consume it, and cloning
// after consumption fails), then attempts to parse it as JSON. Falls back
// to the raw text body, and finally to a bare status code - never
// res.statusText, which is empty over HTTP/2.
// ---------------------------------------------------------------------------
function asNonEmptyString(value: unknown): string | null {
  return typeof value === 'string' && value.trim() !== '' ? value : null
}

async function errorInfoFromResponse(res: Response): Promise<{ message: string; code: string | null }> {
  const text = await res.text().catch(() => '')
  let parsed: unknown = null
  try {
    parsed = text ? JSON.parse(text) : null
  } catch {
    // non-JSON body (e.g. text/plain "Method Not Allowed") - fall through to the raw text
  }
  const textFallback = text.trim() || `HTTP ${res.status}`
  const raw =
    asNonEmptyString((parsed as { error?: { message?: unknown } } | null)?.error?.message) ??
    asNonEmptyString((parsed as { message?: unknown } | null)?.message) ??
    textFallback
  return {
    message: raw.length > 200 ? raw.slice(0, 200) + '...' : raw,
    code: asNonEmptyString((parsed as { error?: { code?: unknown } } | null)?.error?.code),
  }
}

/** A failed request that keeps the error code of the response. */
class RequestError extends Error {
  readonly code: string | null

  constructor(message: string, code: string | null) {
    super(message)
    this.code = code
  }
}

/** The code of a refusal the page words itself, which the proxy only sends with a 503. */
function refusalCode(status: number, code: string | null): string | null {
  return status === 503 && code === PII_DETECTOR_LICENSE_REQUIRED ? code : null
}

function ErrorText({ message, code, isSystemAdmin }: { message: string; code: string | null; isSystemAdmin: boolean }) {
  if (code !== PII_DETECTOR_LICENSE_REQUIRED) return <>{message}</>
  return (
    <>
      {PII_DETECTOR_LICENSE_TEXT}.{isSystemAdmin && <> <LicensePageLink /></>}
    </>
  )
}

// ---------------------------------------------------------------------------
// Cosine similarity helper
// ---------------------------------------------------------------------------
function cosineSimilarity(a: number[], b: number[]): number {
  if (a.length !== b.length || a.length === 0) return 0
  let dot = 0, magA = 0, magB = 0
  for (let i = 0; i < a.length; i++) {
    dot += a[i] * b[i]
    magA += a[i] * a[i]
    magB += b[i] * b[i]
  }
  const denom = Math.sqrt(magA) * Math.sqrt(magB)
  return denom === 0 ? 0 : dot / denom
}

/** How close to the end of the chat still counts as being there. */
const FOLLOW_DISTANCE_PX = 48

export default function PlaygroundPage() {
  const [activeTab, setActiveTab] = useState('')
  const [model, setModel] = useState('')
  const [concreteIdState, setConcreteId] = useState<string | null>(null)
  const [apiKey, setApiKey] = useState('')

  // Chat state
  const [systemPrompt, setSystemPrompt] = useState('You are a helpful assistant.')
  const [message, setMessage] = useState('')
  const [chatHistory, setChatHistory] = useState<ChatMessage[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setErrorState] = useState<string | null>(null)
  const [errorCode, setErrorCode] = useState<string | null>(null)
  const { data: me } = useMe()
  const isSystemAdmin = me?.is_system_admin === true
  const [lastUsage, setLastUsage] = useState<UsageInfo | null>(null)
  const [streaming, setStreaming] = useState(true)
  const [temperature, setTemperature] = useState(DEFAULT_TEMPERATURE)
  const [useModelDefaultTemp, setUseModelDefaultTemp] = useState(true)
  // As typed. Empty leaves the limit to the model: nothing is sent then.
  const [maxTokens, setMaxTokens] = useState('')
  const [attachments, setAttachments] = useState<Attachment[]>([])
  const [dragActive, setDragActive] = useState(false)
  const [preparing, setPreparing] = useState(0)
  const [piiPreviewOn, setPiiPreviewOn] = useState(
    () => localStorage.getItem(PII_PREVIEW_STORAGE_KEY) === 'true',
  )
  const [previews, setPreviews] = useState<Record<string, PreviewEntry>>({})
  const [chatErrorCodes, setChatErrorCodes] = useState<Record<string, string>>({})

  // Embedding state
  const [embedInput, setEmbedInput] = useState('')
  const [embedResult, setEmbedResult] = useState<EmbedResult | null>(null)
  const [embedLoading, setEmbedLoading] = useState(false)
  const [simTextA, setSimTextA] = useState('')
  const [simTextB, setSimTextB] = useState('')
  const [similarity, setSimilarity] = useState<number | null>(null)
  const [simLoading, setSimLoading] = useState(false)

  const chatEndRef = useRef<HTMLDivElement>(null)
  const abortRef = useRef<AbortController | null>(null)
  const followRef = useRef(true)
  const lastScrollTopRef = useRef(0)
  const textareaRef = useRef<HTMLTextAreaElement>(null)
  const composerRef = useRef<HTMLDivElement>(null)
  const wasLoadingRef = useRef(false)
  const fileInputRef = useRef<HTMLInputElement>(null)
  // Mirrors of attachment state for use inside async handlers.
  const attachmentsRef = useRef<Attachment[]>([])
  const errorSeqRef = useRef(0)
  const embedAbortRef = useRef<AbortController | null>(null)
  const simAbortRef = useRef<AbortController | null>(null)
  const preparingRef = useRef(0)
  const generationRef = useRef(0)
  const dragDepthRef = useRef(0)

  const tempLabelId = useId()

  useEffect(() => {
    attachmentsRef.current = attachments
  }, [attachments])

  // Cancel any in-flight request on unmount
  useEffect(() => {
    return () => {
      abortRef.current?.abort()
      embedAbortRef.current?.abort()
      simAbortRef.current?.abort()
    }
  }, [])

  // When an answer has ended the message box takes the focus back, unless the
  // user has moved on.
  useEffect(() => {
    const ended = wasLoadingRef.current && !loading
    wasLoadingRef.current = loading
    if (!ended) return
    const active = document.activeElement
    // The body is where a browser drops the focus of a disabled box.
    if (active === document.body || composerRef.current?.contains(active)) {
      textareaRef.current?.focus({ preventScroll: true })
    }
  }, [loading])

  const { data: modelsData } = useQuery({
    queryKey: ['available-models'],
    queryFn: ({ signal }) => apiClient<AvailableModelsResponse>('/me/available-models', { signal }),
    staleTime: 0,
    refetchOnMount: 'always',
  })

  // Derive available tabs from the model list
  const availableTabs = useMemo(() => {
    const models = modelsData?.models ?? []
    return supportedTypes
      .filter((type) => models.some((m) => m.type === type))
      .map((type) => ({ key: type, label: typeLabels[type] || type }))
  }, [modelsData])

  // Follow the conversation while the user is at its end. Only the chat box
  // scrolls: below desktop width scrollIntoView would move the whole page with it.
  useEffect(() => {
    const box = chatEndRef.current?.closest('[data-chat-scroll]')
    if (followRef.current) box?.scrollTo?.({ top: box.scrollHeight, behavior: 'smooth' })
  }, [chatHistory, loading, previews, error, attachments, preparing])

  // Scrolling up stops the following, returning to the end resumes it. A scroll
  // on its way down, like the one started above, changes nothing.
  function handleChatScroll(e: React.UIEvent<HTMLDivElement>) {
    const box = e.currentTarget
    if (box.scrollHeight - box.scrollTop - box.clientHeight <= FOLLOW_DISTANCE_PX) followRef.current = true
    else if (box.scrollTop < lastScrollTopRef.current) followRef.current = false
    lastScrollTopRef.current = box.scrollTop
  }

  const effectiveTab = activeTab !== '' ? activeTab : (availableTabs[0]?.key ?? '')

  const tabModels = (modelsData?.models ?? []).filter((m) => m.type === effectiveTab)

  const effectiveModel = tabModels.some((m) => m.name === model) ? model : (tabModels[0]?.name ?? '')

  const selectedEntry = tabModels.find((m) => m.name === effectiveModel)
  const isPatternModel = effectiveModel !== '' && (selectedEntry?.pattern === true || isPatternName(effectiveModel))
  const examples = isPatternModel ? (selectedEntry?.examples ?? []) : []
  const concreteId = concreteIdState ?? examples[0] ?? ''
  const concreteIdError =
    isPatternModel && concreteId.trim() !== '' ? validateConcreteId(concreteId.trim(), effectiveModel) : null
  const modelReady = effectiveModel !== '' && (!isPatternModel || (concreteId.trim() !== '' && concreteIdError === null))
  const requestModel = isPatternModel ? concreteId.trim() : effectiveModel

  const maxTokensText = maxTokens.trim()
  const maxTokensValue = Number(maxTokensText)
  const maxTokensError =
    maxTokensText !== '' && !(/^\d+$/.test(maxTokensText) && Number.isSafeInteger(maxTokensValue) && maxTokensValue > 0)
      ? MAX_TOKENS_ERROR
      : undefined

  // The badge reflects the latest user message only, and only while the
  // model it was previewed for is still selected.
  const latestUserId = [...chatHistory].reverse().find((m) => m.role === 'user')?.id
  const latestEntry = latestUserId !== undefined ? previews[latestUserId] : undefined
  const latestPreview =
    latestEntry !== undefined && latestEntry.kind === 'ok' && latestEntry.model === requestModel &&
    latestEntry.credential === credentialFingerprint(apiKey.trim() || sessionToken())
      ? latestEntry
      : null

  const modelOptions: SelectOption[] = tabModels.map((m) => ({
    value: m.name,
    label: m.name,
  }))

  // Every error write bumps a sequence so older async work can tell it was superseded.
  function setError(value: string | null, code: string | null = null) {
    errorSeqRef.current += 1
    setErrorState(value)
    setErrorCode(code)
  }

  function handleTabChange(key: string) {
    setActiveTab(key)
    setConcreteId(null)
    setError(null)
  }

  function handleClear() {
    setError(null)
    if (effectiveTab === 'embedding') {
      setEmbedResult(null)
      setSimilarity(null)
      setEmbedInput('')
      setSimTextA('')
      setSimTextB('')
      embedAbortRef.current?.abort()
      embedAbortRef.current = null
      simAbortRef.current?.abort()
      simAbortRef.current = null
      setEmbedLoading(false)
      setSimLoading(false)
    } else {
      // Abort any in-flight request and invalidate running attachment preparation
      abortRef.current?.abort()
      abortRef.current = null
      setLoading(false)
      invalidatePreparation()
      followRef.current = true
      setChatHistory([])
      setPreviews({})
      setChatErrorCodes({})
      setAttachments([])
      attachmentsRef.current = []
      setLastUsage(null)
    }
  }

  function handlePiiPreviewChange(on: boolean) {
    setPiiPreviewOn(on)
    localStorage.setItem(PII_PREVIEW_STORAGE_KEY, String(on))
  }

  function markFailed(id: string, code: string | null = null) {
    setChatErrorCodes((prev) => ({ ...prev, [id]: code ?? 'unknown' }))
  }

  // Fire-and-forget: runs in parallel with the real request and never
  // affects it. Failures are stored per message and rendered separately.
  async function runPiiPreview(
    messageId: string,
    body: string,
    messageIndex: number,
    token: string,
    signal: AbortSignal,
    previewModel: string,
  ) {
    const credential = credentialFingerprint(token)
    try {
      const res = await fetch(PII_PREVIEW_ENDPOINT, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${token}`,
        },
        body,
        signal,
      })
      if (!res.ok) {
        const text = await res.text().catch(() => '')
        let code = 'unknown'
        let message = ''
        try {
          const parsed = JSON.parse(text) as { error?: { code?: unknown; message?: unknown } }
          code = asNonEmptyString(parsed?.error?.code) ?? code
          message = asNonEmptyString(parsed?.error?.message) ?? ''
        } catch {
          // non-JSON body
        }
        const error: PiiPreviewError = {
          status: res.status,
          code,
          message: message || text.trim().slice(0, 200) || `HTTP ${res.status}`,
        }
        if (signal.aborted) return
        setPreviews((prev) => ({ ...prev, [messageId]: { kind: 'error', model: previewModel, credential, error } }))
        return
      }
      const data = (await res.json()) as PiiPreviewResponse
      if (signal.aborted) return
      const text = data.messages?.[messageIndex]?.text ?? ''
      setPreviews((prev) => ({
        ...prev,
        [messageId]: {
          kind: 'ok',
          model: previewModel,
          credential,
          applies: data.applies,
          reason: data.reason,
          coverage: data.coverage,
          unfilteredTargets: data.unfiltered_targets ?? 0,
          text,
          replacements: data.replacements ?? [],
          truncated: data.truncated === true,
        },
      }))
    } catch (err) {
      if (signal.aborted || (err instanceof DOMException && err.name === 'AbortError')) return
      const message = err instanceof Error ? err.message : 'Request failed'
      setPreviews((prev) => ({
        ...prev,
        [messageId]: {
          kind: 'error',
          model: previewModel,
          credential,
          error: { status: 0, code: 'network', message: message.slice(0, 200) },
        },
      }))
    }
  }

  // Cancels running preparation: late results are discarded and slots freed.
  function invalidatePreparation() {
    generationRef.current += 1
    preparingRef.current = 0
    setPreparing(0)
  }

  async function addFiles(files: File[]) {
    if (files.length === 0) return
    const errors: string[] = []
    const valid: File[] = []
    for (const file of files) {
      const problem = checkFile(file)
      if (problem) errors.push(problem)
      else valid.push(file)
    }

    const generation = generationRef.current
    if (valid.length > 0) {
      preparingRef.current += 1
      setPreparing(preparingRef.current)
    }
    const errorSeq = errorSeqRef.current

    // Fully prepare files first; slots are only taken afterwards so a file that
    // fails never costs a valid file its place. Stop once enough succeeded.
    const prepared: Attachment[] = []
    let untried = 0
    for (let i = 0; i < valid.length; i++) {
      if (prepared.length >= MAX_ATTACHMENTS_PER_MESSAGE) {
        untried = valid.length - i
        break
      }
      try {
        prepared.push(await prepareAttachment(valid[i]))
      } catch (err) {
        errors.push(
          err instanceof AttachmentError ? err.message : `${valid[i].name || 'file'}: failed to read file`,
        )
      }
      if (generation !== generationRef.current) return
    }

    if (valid.length > 0) {
      preparingRef.current -= 1
      setPreparing(preparingRef.current)
    }
    const room = Math.max(0, MAX_ATTACHMENTS_PER_MESSAGE - attachmentsRef.current.length)
    const accepted = prepared.slice(0, room)
    const skipped = prepared.length - accepted.length + untried
    if (accepted.length > 0) {
      const next = [...attachmentsRef.current, ...accepted]
      attachmentsRef.current = next
      setAttachments(next)
    }
    if (skipped > 0) {
      errors.push(
        `${skipped} ${skipped === 1 ? 'file was' : 'files were'} skipped: limit of ${MAX_ATTACHMENTS_PER_MESSAGE} attachments per message`,
      )
    }
    // Never overwrite an error written by a newer batch or request.
    if (errors.length > 0 && errorSeqRef.current === errorSeq) setError(errors.join('. '))
  }

  function handlePaste(e: React.ClipboardEvent<HTMLTextAreaElement>) {
    const files = Array.from(e.clipboardData.files).filter(
      (f) => f.type.startsWith('image/') || f.type === 'application/pdf',
    )
    if (files.length === 0) return
    // Keep default paste when the clipboard also carries text
    if (!e.clipboardData.getData('text/plain')) e.preventDefault()
    void addFiles(files)
  }

  function handleDrop(e: React.DragEvent<HTMLDivElement>) {
    e.preventDefault()
    dragDepthRef.current = 0
    setDragActive(false)
    if (loading) return
    void addFiles(Array.from(e.dataTransfer.files))
  }

  async function handleSend() {
    if (!modelReady || (!message.trim() && attachments.length === 0) || loading) return
    if (preparingRef.current > 0 || maxTokensError !== undefined) return

    const userMessage: ChatMessage = {
      id: localId(),
      role: 'user',
      content: message.trim(),
      ...(attachments.length > 0 ? { attachments } : {}),
    }

    // Cap stored history at MAX_MESSAGES
    const newHistory = [...chatHistory, userMessage].slice(-MAX_MESSAGES)

    // Strip `id` from messages sent to the API
    const messages = [
      ...(systemPrompt.trim()
        ? [{ role: 'system' as const, content: systemPrompt.trim() }]
        : []),
      ...newHistory.map(({ role, content, attachments: atts }) => ({
        role,
        content: buildContent(content, atts),
      })),
    ]

    const requestBody = JSON.stringify({
      model: requestModel,
      messages,
      stream: streaming,
      ...(useModelDefaultTemp ? {} : { temperature }),
      // Newer OpenAI models reject max_tokens.
      ...(maxTokensText === '' ? {} : { max_completion_tokens: maxTokensValue }),
    })
    if (requestBodySize(requestBody) > MAX_REQUEST_BYTES) {
      setError(REQUEST_TOO_LARGE_MESSAGE)
      return
    }

    // Cancel any previous in-flight request
    abortRef.current?.abort()
    const controller = new AbortController()
    abortRef.current = controller

    invalidatePreparation()
    followRef.current = true
    setChatHistory(newHistory)
    // Drop preview state for messages that rolled out of the capped history.
    const keptIds = new Set(newHistory.map((m) => m.id))
    const prune = <T,>(prev: Record<string, T>): Record<string, T> =>
      Object.fromEntries(Object.entries(prev).filter(([k]) => keptIds.has(k)))
    setPreviews(prune)
    setChatErrorCodes(prune)
    setMessage('')
    setAttachments([])
    attachmentsRef.current = []
    setLoading(true)
    setError(null)

    const token = apiKey.trim() || requestToken()
    if (token === null) return
    const startTime = Date.now()

    if (piiPreviewOn) {
      void runPiiPreview(userMessage.id, requestBody, messages.length - 1, token, controller.signal, requestModel)
    }

    try {
      const res = await fetch(CHAT_ENDPOINT, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${token}`,
        },
        body: requestBody,
        signal: controller.signal,
      })

      if (res.status === 401) {
        // Show error instead of logging out — the 401 may come from an
        // upstream provider (no API key configured for the model), not
        // from the proxy rejecting our session.
        markFailed(userMessage.id)
        setError('Authentication failed. Check that the model has a valid upstream API key configured.')
        return
      }

      if (!res.ok) {
        const info = await errorInfoFromResponse(res)
        if (controller.signal.aborted) return
        markFailed(userMessage.id, res.status === 503 ? info.code : null)
        setError(info.message, refusalCode(res.status, info.code))
        return
      }

      if (streaming) {
        const reader = res.body?.getReader()
        if (!reader) {
          setError('Streaming not supported')
          return
        }

        const decoder = new TextDecoder()
        let buffer = ''
        const assistantId = localId()

        // Add an empty assistant message that will be filled by deltas
        setChatHistory((prev) => [
          ...prev,
          { id: assistantId, role: 'assistant', content: '' },
        ])

        let finalUsage: {
          prompt_tokens: number
          completion_tokens: number
          total_tokens: number
        } | null = null

        let fullContent = ''

        try {
          while (true) {
            const { done, value } = await reader.read()
            if (controller.signal.aborted) return
            if (done) break

            buffer += decoder.decode(value, { stream: true })
            const lines = buffer.split('\n')
            buffer = lines.pop() ?? ''

            let chunkContent = ''
            for (const line of lines) {
              const trimmed = line.trim()
              if (!trimmed || trimmed === 'data: [DONE]') continue
              if (!trimmed.startsWith('data: ')) continue

              try {
                const json = JSON.parse(trimmed.slice(6)) as {
                  choices?: { delta?: { content?: string } }[]
                  usage?: {
                    prompt_tokens?: number
                    completion_tokens?: number
                    total_tokens?: number
                  }
                }
                const delta = json.choices?.[0]?.delta?.content
                if (delta) {
                  chunkContent += delta
                }
                if (json.usage) {
                  finalUsage = {
                    prompt_tokens: json.usage.prompt_tokens ?? 0,
                    completion_tokens: json.usage.completion_tokens ?? 0,
                    total_tokens: json.usage.total_tokens ?? 0,
                  }
                }
              } catch {
                // Skip unparseable SSE lines
              }
            }

            if (chunkContent) {
              fullContent += chunkContent
              const snapshot = fullContent
              setChatHistory((prev) =>
                prev.map((msg) =>
                  msg.id === assistantId
                    ? { ...msg, content: snapshot }
                    : msg,
                ),
              )
            }
          }
        } finally {
          reader.releaseLock()
        }

        const duration = (Date.now() - startTime) / 1000
        setLastUsage(finalUsage ? { ...finalUsage, duration } : null)
      } else {
        const data = (await res.json()) as {
          choices?: { message?: { content?: string } }[]
          usage?: {
            prompt_tokens?: number
            completion_tokens?: number
            total_tokens?: number
          }
        }

        if (controller.signal.aborted) return
        const duration = (Date.now() - startTime) / 1000
        const assistantContent = data.choices?.[0]?.message?.content ?? ''
        setChatHistory((prev) => [
          ...prev,
          { id: localId(), role: 'assistant', content: assistantContent },
        ])

        if (data.usage) {
          setLastUsage({
            prompt_tokens: data.usage.prompt_tokens ?? 0,
            completion_tokens: data.usage.completion_tokens ?? 0,
            total_tokens: data.usage.total_tokens ?? 0,
            duration,
          })
        }
      }
    } catch (err) {
      if (controller.signal.aborted) return
      if (err instanceof DOMException && err.name === 'AbortError') return
      const raw = err instanceof Error ? err.message : 'Request failed'
      markFailed(userMessage.id)
      setError(raw.length > 200 ? raw.slice(0, 200) + '...' : raw)
    } finally {
      // A cleared or superseded request must not reset loading for a newer one
      if (!controller.signal.aborted) setLoading(false)
    }
  }

  async function fetchEmbeddings(
    input: string | string[],
    signal: AbortSignal,
  ): Promise<number[][]> {
    const token = apiKey.trim() || requestToken()
    if (token === null) throw new Error('Session changed')
    const res = await fetch(EMBEDDINGS_ENDPOINT, {
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        Authorization: `Bearer ${token}`,
      },
      body: JSON.stringify({ model: requestModel, input }),
      signal,
    })
    if (!res.ok) {
      const info = await errorInfoFromResponse(res)
      throw new RequestError(info.message, refusalCode(res.status, info.code))
    }
    const data = (await res.json()) as { data?: { embedding?: number[] }[] }
    return (data.data ?? []).map((d) => d.embedding ?? [])
  }

  async function handleEmbed() {
    if (!modelReady || !embedInput.trim() || embedLoading) return
    const controller = new AbortController()
    embedAbortRef.current = controller
    setEmbedLoading(true)
    setError(null)
    try {
      const vectors = await fetchEmbeddings(embedInput.trim(), controller.signal)
      if (controller.signal.aborted) return
      const vector = vectors[0] ?? []
      setEmbedResult({ dimensions: vector.length, vector })
    } catch (err) {
      if (controller.signal.aborted) return
      setError(err instanceof Error ? err.message : 'Request failed', err instanceof RequestError ? err.code : null)
    } finally {
      if (!controller.signal.aborted) setEmbedLoading(false)
    }
  }

  async function handleCompare() {
    if (!modelReady || !simTextA.trim() || !simTextB.trim() || simLoading) return
    const controller = new AbortController()
    simAbortRef.current = controller
    setSimLoading(true)
    setError(null)
    try {
      const vectors = await fetchEmbeddings([simTextA.trim(), simTextB.trim()], controller.signal)
      if (controller.signal.aborted) return
      const vecA = vectors[0]
      const vecB = vectors[1]
      if (!vecA?.length || !vecB?.length) {
        setError('Unexpected response: expected two embeddings')
        return
      }
      setSimilarity(cosineSimilarity(vecA, vecB))
    } catch (err) {
      if (controller.signal.aborted) return
      setError(err instanceof Error ? err.message : 'Request failed', err instanceof RequestError ? err.code : null)
    } finally {
      if (!controller.signal.aborted) setSimLoading(false)
    }
  }

  const canSend =
    modelReady && maxTokensError === undefined && (!!message.trim() || attachments.length > 0) && !loading && preparing === 0
  const isEmbedding = effectiveTab === 'embedding'

  return (
    <div className="flex flex-col overflow-hidden lg:h-[calc(100vh-4rem)]">
      <div className="shrink-0 mb-4">
        <PageHeader title="Playground" description="Test models interactively" />
        {availableTabs.length > 1 && (
          <div className="mt-3">
            <TabSwitcher
              tabs={availableTabs}
              activeKey={effectiveTab}
              onChange={handleTabChange}
            />
          </div>
        )}
      </div>

      <div className="flex gap-4 flex-1 min-h-0 max-lg:flex-col">

        {/* ================================================================
            LEFT PANEL — 32% — Configuration
        ================================================================ */}
        <div className="w-full lg:w-[32%] shrink-0 flex flex-col rounded-xl border border-border bg-bg-secondary overflow-hidden">
          {/* Panel header */}
          <div className="shrink-0 flex items-center gap-2.5 px-5 py-4 border-b border-border">
            <svg
              className="h-4 w-4 text-text-tertiary shrink-0"
              fill="none"
              viewBox="0 0 24 24"
              stroke="currentColor"
              strokeWidth={1.75}
              aria-hidden="true"
            >
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M10.325 4.317c.426-1.756 2.924-1.756 3.35 0a1.724 1.724 0 002.573 1.066c1.543-.94 3.31.826 2.37 2.37a1.724 1.724 0 001.065 2.572c1.756.426 1.756 2.924 0 3.35a1.724 1.724 0 00-1.066 2.573c.94 1.543-.826 3.31-2.37 2.37a1.724 1.724 0 00-2.572 1.065c-.426 1.756-2.924 1.756-3.35 0a1.724 1.724 0 00-2.573-1.066c-1.543.94-3.31-.826-2.37-2.37a1.724 1.724 0 00-1.065-2.572c-1.756-.426-1.756-2.924 0-3.35a1.724 1.724 0 001.066-2.573c-.94-1.543.826-3.31 2.37-2.37.996.608 2.296.07 2.572-1.065z"
              />
              <path
                strokeLinecap="round"
                strokeLinejoin="round"
                d="M15 12a3 3 0 11-6 0 3 3 0 016 0z"
              />
            </svg>
            <span className="text-sm font-medium text-text-primary">Configuration</span>
          </div>

          {/* Scrollable config body */}
          <div className="flex-1 overflow-y-auto px-5 py-5 space-y-5">

            {/* Model selector */}
            <div>
              <ConfigLabel>Model</ConfigLabel>
              <Select
                options={modelOptions}
                value={effectiveModel}
                onChange={(v) => { setModel(v); setConcreteId(null) }}
                placeholder={
                  modelsData
                    ? modelOptions.length === 0
                      ? 'No models available'
                      : 'Select a model...'
                    : 'Loading models...'
                }
                searchable={modelOptions.length > 8}
                disabled={modelOptions.length === 0}
                fullWidth
              />
              {isPatternModel && (
                <div className="mt-3">
                  <Input
                    label="Model id"
                    value={concreteId}
                    onChange={(e) => setConcreteId(e.target.value)}
                    placeholder={`${patternPrefix(effectiveModel)}...`}
                    description={`Concrete model id to send. Must start with '${patternPrefix(effectiveModel)}'.`}
                    error={concreteIdError ?? undefined}
                    required
                    spellCheck={false}
                    autoComplete="off"
                  />
                  {examples.length > 0 && (
                    <div className="mt-2 flex flex-wrap gap-1" role="group" aria-label="Suggested model ids">
                      {examples.map((id) => (
                        <button
                          key={id}
                          type="button"
                          onClick={() => setConcreteId(id)}
                          aria-pressed={concreteId.trim() === id}
                          className="rounded-md border border-border bg-bg-tertiary px-2 py-1 font-mono text-xs text-text-secondary hover:border-accent hover:text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent"
                        >
                          {id}
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </div>

            {/* Chat/completion-only controls */}
            {!isEmbedding && (
              <>
                {/* Streaming toggle */}
                <div className="flex items-center justify-between">
                  <ConfigLabel>Stream response</ConfigLabel>
                  <Toggle
                    aria-label="Stream response"
                    checked={streaming}
                    onChange={setStreaming}
                    size="sm"
                  />
                </div>

                {/* PII preview toggle */}
                <div className="flex items-center justify-between gap-3">
                  <ConfigLabel>Show what the provider sees</ConfigLabel>
                  <Toggle
                    aria-label="Show what the provider sees"
                    checked={piiPreviewOn}
                    onChange={handlePiiPreviewChange}
                    size="sm"
                  />
                </div>

                {/* System prompt */}
                <div>
                  <ConfigLabel>System prompt</ConfigLabel>
                  <Textarea
                    value={systemPrompt}
                    onChange={(e) => setSystemPrompt(e.target.value)}
                    placeholder="You are a helpful assistant."
                    rows={4}
                    className="font-mono text-xs"
                    disabled={loading}
                  />
                </div>

                {/* Advanced Parameters collapsible */}
                <details className="group">
                  <summary className="flex items-center justify-between cursor-pointer list-none select-none">
                    <span className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary">
                      Advanced parameters
                    </span>
                    {/* The send button is off, also while the section is closed. */}
                    {maxTokensError && (
                      <span className="ml-auto mr-2 whitespace-nowrap text-[10px] text-error group-open:hidden">Check max tokens</span>
                    )}
                    <svg
                      className="h-3.5 w-3.5 text-text-tertiary transition-transform duration-200 group-open:rotate-180"
                      fill="none"
                      viewBox="0 0 24 24"
                      stroke="currentColor"
                      strokeWidth={2}
                      aria-hidden="true"
                    >
                      <path strokeLinecap="round" strokeLinejoin="round" d="M19 9l-7 7-7-7" />
                    </svg>
                  </summary>

                  <div className="mt-4 space-y-5">

                    {/* Temperature */}
                    <div>
                      <div className="flex items-center justify-between">
                        <ConfigLabel>Model default temperature</ConfigLabel>
                        <Toggle
                          aria-label="Model default temperature"
                          checked={useModelDefaultTemp}
                          onChange={setUseModelDefaultTemp}
                          size="sm"
                        />
                      </div>
                      <p className="text-[10px] text-text-tertiary mt-1 mb-3">
                        Some models (e.g. Claude 5.5) only accept their default temperature.
                      </p>
                      <div className="flex items-center justify-between mb-1.5">
                        <label
                          id={tempLabelId}
                          className="text-[10px] font-medium tracking-widest uppercase text-text-tertiary"
                        >
                          Temperature
                        </label>
                        <span className="px-2 py-0.5 rounded-full bg-accent/15 text-accent text-xs font-mono">
                          {useModelDefaultTemp ? 'default' : temperature.toFixed(1)}
                        </span>
                      </div>
                      <input
                        type="range"
                        min={0}
                        max={2}
                        step={0.1}
                        value={temperature}
                        aria-labelledby={tempLabelId}
                        disabled={useModelDefaultTemp}
                        onChange={(e) => setTemperature(parseFloat(e.target.value))}
                        className="w-full h-1.5 rounded-full appearance-none bg-bg-tertiary cursor-pointer accent-accent disabled:opacity-40 disabled:cursor-not-allowed"
                      />
                      <div className="flex justify-between mt-1">
                        <span className="text-[10px] text-text-tertiary">0</span>
                        <span className="text-[10px] text-text-tertiary">2</span>
                      </div>
                    </div>

                    {/* Max Tokens */}
                    <Input
                      label="Max tokens"
                      inputMode="numeric"
                      autoComplete="off"
                      value={maxTokens}
                      onChange={(e) => setMaxTokens(e.target.value)}
                      placeholder="Model default"
                      error={maxTokensError}
                    />

                    {/* API Key override */}
                    <Input
                      label="API key override"
                      type="password"
                      value={apiKey}
                      onChange={(e) => setApiKey(e.target.value)}
                      placeholder="Session key (default)"
                      description="Leave empty to use your session key."
                    />

                  </div>
                </details>
              </>
            )}

            {/* Embedding-only controls */}
            {isEmbedding && (
              <Input
                label="API key override"
                type="password"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                placeholder="Session key (default)"
                description="Leave empty to use your session key."
              />
            )}

          </div>
        </div>

        {/* ================================================================
            RIGHT PANEL — 68% — Chat or Embedding
        ================================================================ */}
        <div className="flex-1 flex flex-col rounded-xl border border-border bg-bg-secondary min-h-0 overflow-hidden max-lg:flex-none">

          {/* Top bar */}
          <div className="shrink-0 flex items-center justify-between px-5 py-3.5 border-b border-border">
            <div className="flex items-center gap-3 max-lg:min-w-0 max-lg:flex-wrap">
              {effectiveModel ? (
                <span className="px-2.5 py-1 rounded-full bg-accent/15 border border-accent/20 text-accent text-xs font-medium truncate max-w-[220px] max-lg:min-w-0">
                  {effectiveModel}
                </span>
              ) : (
                <span className="px-2.5 py-1 rounded-full bg-bg-tertiary border border-border text-text-tertiary text-xs">
                  No model selected
                </span>
              )}
              {!isEmbedding && piiPreviewOn && latestPreview !== null && (
                <Badge
                  variant={piiBadgeFor(latestPreview).variant}
                  title={piiBadgeFor(latestPreview).title}
                >
                  {piiBadgeFor(latestPreview).text}
                </Badge>
              )}
              {!isEmbedding && (
                <div className="flex items-center gap-1.5">
                  <span className="relative flex h-2 w-2">
                    <span className="animate-ping absolute inline-flex h-full w-full rounded-full bg-success opacity-75" />
                    <span className="relative inline-flex rounded-full h-2 w-2 bg-success" />
                  </span>
                  <span className="text-xs text-text-tertiary">Ready</span>
                </div>
              )}
            </div>
            <Button
              variant="ghost"
              size="sm"
              onClick={handleClear}
              disabled={
                isEmbedding
                  ? !embedInput && !simTextA && !simTextB && embedResult === null && similarity === null
                  : chatHistory.length === 0 && attachments.length === 0 && preparing === 0
              }
            >
              Clear
            </Button>
          </div>

          {/* ---- CHAT PANEL ---- */}
          {!isEmbedding && (
            <>
              {/* Chat messages — scrollable */}
              <div
                data-chat-scroll
                onScroll={handleChatScroll}
                className="flex-1 min-h-0 overflow-y-auto overflow-x-hidden px-5 py-5 space-y-5 max-lg:flex-none max-lg:h-[max(12rem,calc(75dvh-15rem))]"
              >
                {chatHistory.length === 0 && !loading && (
                  <div className="flex items-center justify-center py-20">
                    <p className="text-sm text-text-tertiary">
                      Send a message to start chatting
                    </p>
                  </div>
                )}

                {chatHistory.map((msg) => (
                  <Fragment key={msg.id}>
                    <div
                      className={cn(
                        'flex gap-3',
                        msg.role === 'user' ? 'justify-end' : 'justify-start',
                      )}
                    >
                      {msg.role === 'assistant' && (
                        <div className="shrink-0 w-8 h-8 rounded-lg bg-bg-tertiary border border-border flex items-center justify-center mt-0.5">
                          <svg
                            className="h-4 w-4 text-accent"
                            fill="none"
                            viewBox="0 0 24 24"
                            stroke="currentColor"
                            strokeWidth={1.75}
                            aria-hidden="true"
                          >
                            <path
                              strokeLinecap="round"
                              strokeLinejoin="round"
                              d="M9.75 3.104v5.714a2.25 2.25 0 01-.659 1.591L5 14.5M9.75 3.104c-.251.023-.501.05-.75.082m.75-.082a24.301 24.301 0 014.5 0m0 0v5.714c0 .597.237 1.17.659 1.591L19.8 15.3M14.25 3.104c.251.023.501.05.75.082M19.8 15.3l-1.57.393A9.065 9.065 0 0112 15a9.065 9.065 0 00-6.23-.693L5 14.5m14.8.8l1.402 1.402c1 1 .03 2.798-1.402 2.798H4.2c-1.432 0-2.402-1.799-1.402-2.798L4.2 15.3"
                            />
                          </svg>
                        </div>
                      )}

                      <div
                        className={cn(
                          'min-w-0 px-5 py-4 text-sm leading-relaxed max-w-[80%] [overflow-wrap:anywhere]',
                          msg.role === 'user'
                            ? 'bg-accent/10 border border-accent/20 rounded-2xl rounded-tr-sm text-text-primary'
                            : 'bg-bg-secondary border border-border rounded-2xl rounded-tl-sm text-text-primary',
                        )}
                      >
                        {msg.role === 'user' ? (
                          <>
                            {msg.attachments && msg.attachments.length > 0 && (
                              <MessageAttachments attachments={msg.attachments} />
                            )}
                            {msg.content && <p className="whitespace-pre-wrap">{msg.content}</p>}
                          </>
                        ) : (
                          <AssistantMessageContent content={msg.content} />
                        )}
                      </div>
                    </div>
                    {msg.role === 'user' && piiPreviewOn && previews[msg.id] !== undefined && (
                      <div className="flex min-w-0 justify-end">
                        <PreviewBlock
                          entry={previews[msg.id]}
                          chatErrorCode={chatErrorCodes[msg.id] ?? null}
                          isSystemAdmin={isSystemAdmin}
                        />
                      </div>
                    )}
                  </Fragment>
                ))}

                {/* Non-streaming loading indicator */}
                {loading && !streaming && (
                  <div className="flex gap-3 justify-start">
                    <div className="shrink-0 w-8 h-8 rounded-lg bg-bg-tertiary border border-border flex items-center justify-center">
                      <svg
                        className="h-4 w-4 text-accent"
                        fill="none"
                        viewBox="0 0 24 24"
                        stroke="currentColor"
                        strokeWidth={1.75}
                        aria-hidden="true"
                      >
                        <path
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          d="M9.75 3.104v5.714a2.25 2.25 0 01-.659 1.591L5 14.5M9.75 3.104c-.251.023-.501.05-.75.082m.75-.082a24.301 24.301 0 014.5 0m0 0v5.714c0 .597.237 1.17.659 1.591L19.8 15.3M14.25 3.104c.251.023.501.05.75.082M19.8 15.3l-1.57.393A9.065 9.065 0 0112 15a9.065 9.065 0 00-6.23-.693L5 14.5m14.8.8l1.402 1.402c1 1 .03 2.798-1.402 2.798H4.2c-1.432 0-2.402-1.799-1.402-2.798L4.2 15.3"
                        />
                      </svg>
                    </div>
                    <div className="px-5 py-4 bg-bg-secondary border border-border rounded-2xl rounded-tl-sm">
                      <div className="flex gap-1 items-center">
                        <span
                          className="w-2 h-2 rounded-full bg-accent animate-bounce"
                          style={{ animationDelay: '0ms' }}
                        />
                        <span
                          className="w-2 h-2 rounded-full bg-accent animate-bounce"
                          style={{ animationDelay: '150ms' }}
                        />
                        <span
                          className="w-2 h-2 rounded-full bg-accent animate-bounce"
                          style={{ animationDelay: '300ms' }}
                        />
                      </div>
                    </div>
                  </div>
                )}

                <div ref={chatEndRef} />
              </div>

              {/* Input area — sticky bottom */}
              <div className="shrink-0 border-t border-border px-5 py-4">

                {/* Error banner */}
                {error !== null && (
                  <div
                    role="alert"
                    className="mb-3 rounded-lg border border-error/40 bg-error/10 px-4 py-3 text-sm text-error"
                  >
                    <ErrorText message={error} code={errorCode} isSystemAdmin={isSystemAdmin} />
                  </div>
                )}

                <div
                  ref={composerRef}
                  onDragEnter={(e) => {
                    e.preventDefault()
                    dragDepthRef.current += 1
                    setDragActive(true)
                  }}
                  onDragOver={(e) => e.preventDefault()}
                  onDragLeave={() => {
                    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1)
                    if (dragDepthRef.current === 0) setDragActive(false)
                  }}
                  onDrop={handleDrop}
                  data-testid="composer"
                  className={cn(
                    'rounded-xl border bg-bg-tertiary focus-within:border-accent/60 focus-within:ring-1 focus-within:ring-accent/30 transition-colors duration-150',
                    dragActive ? 'border-accent' : 'border-border',
                  )}
                >
                  {(attachments.length > 0 || preparing > 0) && (
                    <div className="flex flex-wrap items-center gap-2 px-4 pt-3">
                      {attachments.map((a) => (
                        <AttachmentChip
                          key={a.id}
                          attachment={a}
                          onRemove={() => setAttachments((prev) => prev.filter((x) => x.id !== a.id))}
                        />
                      ))}
                      {preparing > 0 && (
                        <span role="status" className="text-xs text-text-tertiary">
                          Preparing attachments...
                        </span>
                      )}
                    </div>
                  )}
                  <textarea
                    ref={textareaRef}
                    value={message}
                    onChange={(e) => setMessage(e.target.value)}
                    onPaste={handlePaste}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter' && !e.shiftKey) {
                        e.preventDefault()
                        void handleSend()
                      }
                    }}
                    placeholder="Type your message..."
                    rows={3}
                    disabled={loading}
                    className={cn(
                      'block w-full bg-transparent px-4 pt-4 pb-2 text-sm text-text-primary placeholder:text-text-tertiary resize-none',
                      'focus:outline-none',
                      loading && 'opacity-50 cursor-not-allowed',
                    )}
                  />
                  <div className="flex items-center justify-between px-4 pb-3 pt-1">
                    <div className="flex items-center gap-3">
                      <input
                        ref={fileInputRef}
                        type="file"
                        multiple
                        accept={ACCEPTED_ATTACHMENT_TYPES}
                        aria-label="Attachment file input"
                        tabIndex={-1}
                        className="hidden"
                        onChange={(e) => {
                          const files = Array.from(e.target.files ?? [])
                          e.target.value = ''
                          void addFiles(files)
                        }}
                      />
                      <button
                        type="button"
                        disabled={loading || attachments.length >= MAX_ATTACHMENTS_PER_MESSAGE}
                        onClick={() => fileInputRef.current?.click()}
                        aria-label="Attach files"
                        aria-busy={preparing > 0}
                        className="flex items-center justify-center w-8 h-8 rounded-lg text-text-tertiary hover:text-text-primary hover:bg-bg-secondary transition-colors duration-150 focus:outline-none focus:ring-2 focus:ring-accent disabled:opacity-50 disabled:cursor-not-allowed"
                      >
                        <svg className="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={1.75} aria-hidden="true">
                          <path strokeLinecap="round" strokeLinejoin="round" d="M18.375 12.739l-7.693 7.693a4.5 4.5 0 01-6.364-6.364l10.94-10.94A3 3 0 1119.5 7.372L8.552 18.32m.009-.01l-.01.01m5.699-9.941l-7.81 7.81a1.5 1.5 0 002.112 2.13" />
                        </svg>
                      </button>
                      <span className="text-xs text-text-tertiary">
                        Enter to send · Shift+Enter for new line
                      </span>
                    </div>
                    <button
                      type="button"
                      disabled={!canSend}
                      onClick={() => void handleSend()}
                      className={cn(
                        'flex items-center justify-center w-8 h-8 rounded-lg transition-all duration-150',
                        'focus:outline-none focus:ring-2 focus:ring-accent focus:ring-offset-2 focus:ring-offset-bg-tertiary',
                        canSend
                          /* text-white on the brand gradient: allow-listed brand contrast */
                          ? 'bg-linear-to-br from-[var(--gradient-start)] via-[var(--gradient-mid)] to-[var(--gradient-end)] text-white hover:brightness-110 hover:shadow-[0_0_16px_var(--color-accent-glow)] cursor-pointer'
                          : cn(
                              'bg-bg-secondary border border-border text-text-tertiary cursor-not-allowed',
                              !loading && 'opacity-50',
                            ),
                      )}
                      aria-label="Send message"
                    >
                      {loading ? (
                        <span
                          role="status"
                          aria-label="Loading"
                          className="inline-block h-4 w-4 animate-spin rounded-full border-2 border-accent border-t-transparent"
                        />
                      ) : (
                        <svg
                          className="h-4 w-4"
                          fill="none"
                          viewBox="0 0 24 24"
                          stroke="currentColor"
                          strokeWidth={2.5}
                          aria-hidden="true"
                        >
                          <path strokeLinecap="round" strokeLinejoin="round" d="M5 15l7-7 7 7" />
                        </svg>
                      )}
                    </button>
                  </div>
                </div>

                {/* Usage stats — below input */}
                {lastUsage !== null && (
                  <div className="flex items-center gap-2.5 px-2 pt-2">
                    <svg
                      className="h-3.5 w-3.5 shrink-0 text-accent"
                      fill="currentColor"
                      viewBox="0 0 24 24"
                      aria-hidden="true"
                    >
                      <path d="M13 2L3 14h9l-1 8 10-12h-9l1-8z" />
                    </svg>
                    <span className="font-mono text-xs text-text-tertiary">
                      {lastUsage.prompt_tokens.toLocaleString()} prompt
                      {' + '}
                      {lastUsage.completion_tokens.toLocaleString()} completion
                      {' = '}
                      {lastUsage.total_tokens.toLocaleString()} total
                      {' · '}
                      {lastUsage.duration.toFixed(1)}s
                    </span>
                  </div>
                )}
              </div>
            </>
          )}

          {/* ---- EMBEDDING PANEL ---- */}
          {isEmbedding && (
            <div className="flex-1 min-h-0 overflow-y-auto px-5 py-5 space-y-4">

              {/* Error banner */}
              {error !== null && (
                <div
                  role="alert"
                  className="rounded-lg border border-error/40 bg-error/10 px-4 py-3 text-sm text-error"
                >
                  <ErrorText message={error} code={errorCode} isSystemAdmin={isSystemAdmin} />
                </div>
              )}

              {/* Generate Embedding card */}
              <div className="rounded-xl border border-border bg-bg-secondary p-5 space-y-4">
                <h3 className="text-sm font-medium text-text-primary">Generate Embedding</h3>
                <Textarea
                  value={embedInput}
                  onChange={(e) => setEmbedInput(e.target.value)}
                  placeholder="Enter text to embed..."
                  rows={4}
                  disabled={embedLoading}
                  aria-label="Text to embed"
                />
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => void handleEmbed()}
                  disabled={!modelReady || !embedInput.trim() || embedLoading}
                  loading={embedLoading}
                >
                  Generate Embedding
                </Button>

                {embedResult !== null && (
                  <div className="mt-4 space-y-2">
                    <div className="flex gap-4 text-sm">
                      <span className="text-text-tertiary">Dimensions:</span>
                      <span className="font-mono text-text-primary">{embedResult.dimensions}</span>
                    </div>
                    <div>
                      <span className="text-sm text-text-tertiary">Vector:</span>
                      <pre className="mt-1 bg-bg-primary rounded-lg p-4 font-mono text-xs border border-border overflow-x-auto">
                        [{embedResult.vector.slice(0, 8).map((v) => v.toFixed(6)).join(', ')}{embedResult.dimensions > 8 ? ', ...' : ''}]
                      </pre>
                    </div>
                  </div>
                )}
              </div>

              {/* Similarity Comparison card */}
              <div className="rounded-xl border border-border bg-bg-secondary p-5 space-y-4">
                <h3 className="text-sm font-medium text-text-primary">Similarity Comparison</h3>
                <Textarea
                  value={simTextA}
                  onChange={(e) => setSimTextA(e.target.value)}
                  placeholder="Enter first text..."
                  rows={3}
                  disabled={simLoading}
                  aria-label="First text for comparison"
                />
                <Textarea
                  value={simTextB}
                  onChange={(e) => setSimTextB(e.target.value)}
                  placeholder="Enter second text..."
                  rows={3}
                  disabled={simLoading}
                  aria-label="Second text for comparison"
                />
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => void handleCompare()}
                  disabled={!modelReady || !simTextA.trim() || !simTextB.trim() || simLoading}
                  loading={simLoading}
                >
                  Compare
                </Button>

                {similarity !== null && (
                  <div className="mt-4 flex items-center gap-3">
                    <span className="text-sm text-text-tertiary">Cosine Similarity:</span>
                    <span className="px-3 py-1.5 rounded-full bg-accent/15 border border-accent/20 text-accent font-mono text-sm font-medium">
                      {similarity.toFixed(4)}
                    </span>
                  </div>
                )}
              </div>

            </div>
          )}

        </div>

      </div>
    </div>
  )
}
