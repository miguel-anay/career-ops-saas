'use client'

import { Suspense, useEffect, useState } from 'react'
import { useRouter, useSearchParams } from 'next/navigation'
import { Button } from '@/components/ui/button'
import { ApiError, apiGet, apiPost } from '@/lib/api'
import { isAuthenticated } from '@/lib/auth'
import { currentPath, rememberReturnTo } from '@/lib/return-to'
import { describeScope } from '@/features/connected-apps/scopes'

interface ConsentRequest {
  client_name: string
  client_id: string
  redirect_host: string
  scopes: string[]
}

type State =
  | { kind: 'loading' }
  | { kind: 'ready'; request: ConsentRequest }
  | { kind: 'gone' }
  | { kind: 'error' }

function clientHost(clientId: string): string {
  try {
    return new URL(clientId).host
  } catch {
    return clientId
  }
}

// OAuth consent screen for MCP clients (design.md D5). The API validated the
// client and stored the pending request before sending the browser here; this
// page only shows it and records the user's answer. Nothing is granted
// without an explicit click on "Allow".
function Consent() {
  const router = useRouter()
  const requestId = useSearchParams().get('request')
  const [state, setState] = useState<State>({ kind: 'loading' })
  const [submitting, setSubmitting] = useState(false)

  useEffect(() => {
    if (!requestId) {
      setState({ kind: 'gone' })
      return
    }
    if (!isAuthenticated()) {
      // Sign in first, then come back to this exact request.
      rememberReturnTo(currentPath())
      router.replace('/login')
      return
    }
    let cancelled = false
    apiGet<ConsentRequest>(`/api/oauth/requests/${encodeURIComponent(requestId)}`)
      .then((request) => {
        if (!cancelled) setState({ kind: 'ready', request })
      })
      .catch((err: unknown) => {
        if (cancelled) return
        setState({ kind: err instanceof ApiError && err.status === 404 ? 'gone' : 'error' })
      })
    return () => {
      cancelled = true
    }
  }, [requestId, router])

  const decide = async (approve: boolean) => {
    if (!requestId) return
    setSubmitting(true)
    try {
      const { redirect_url } = await apiPost<{ redirect_url: string }>(
        `/api/oauth/requests/${encodeURIComponent(requestId)}/decision`,
        { approve }
      )
      window.location.href = redirect_url
    } catch (err: unknown) {
      setSubmitting(false)
      setState({ kind: err instanceof ApiError && err.status === 404 ? 'gone' : 'error' })
    }
  }

  if (state.kind === 'loading') {
    return <p className="text-gray-600">Loading…</p>
  }
  if (state.kind === 'gone') {
    return (
      <div className="space-y-2 text-center">
        <h1 className="text-xl font-bold text-gray-900">This request is no longer available</h1>
        <p className="text-sm text-gray-600">
          It expired or was already answered. Start the connection again from your application.
        </p>
      </div>
    )
  }
  if (state.kind === 'error') {
    return (
      <div className="space-y-2 text-center">
        <h1 className="text-xl font-bold text-gray-900">Something went wrong</h1>
        <p className="text-sm text-gray-600">Nothing was granted. Start the connection again from your application.</p>
      </div>
    )
  }

  const { request } = state
  return (
    <div className="space-y-6">
      <div className="space-y-2 text-center">
        <h1 className="text-xl font-bold text-gray-900">{request.client_name} wants to access your Career Ops account</h1>
        <p className="text-sm text-gray-600">
          Application from <span className="font-medium">{clientHost(request.client_id)}</span>. After you answer, you
          will be sent to <span className="font-medium">{request.redirect_host}</span>.
        </p>
      </div>
      <div>
        <p className="text-sm font-medium text-gray-900">It will be able to:</p>
        <ul className="mt-2 list-disc space-y-1 pl-5 text-sm text-gray-700">
          {request.scopes.map((scope) => (
            <li key={scope}>{describeScope(scope)}</li>
          ))}
        </ul>
      </div>
      <p className="text-xs text-gray-500">
        Only allow applications you started connecting yourself. You can revoke access at any time in Configuración.
      </p>
      <div className="flex gap-3">
        <Button className="flex-1" variant="outline" disabled={submitting} onClick={() => decide(false)}>
          Deny
        </Button>
        <Button className="flex-1" disabled={submitting} onClick={() => decide(true)}>
          Allow
        </Button>
      </div>
    </div>
  )
}

export default function OAuthConsentPage() {
  return (
    <div className="min-h-screen flex items-center justify-center bg-gray-50">
      <div className="w-full max-w-md p-8 bg-white rounded-lg shadow-md">
        <Suspense fallback={<p className="text-gray-600">Loading…</p>}>
          <Consent />
        </Suspense>
      </div>
    </div>
  )
}
