'use client'

import { useCallback, useEffect, useState } from 'react'
import { toast } from 'sonner'
import { Button } from '@/components/ui/button'
import { apiDelete, apiGet } from '@/lib/api'
import { describeScope } from './scopes'

interface ConnectedApp {
  id: string
  client_name: string
  client_id: string
  scopes: string[]
  created_at: string
  last_used_at: string | null
}

function formatDate(iso: string | null): string {
  if (!iso) return 'never'
  return new Date(iso).toLocaleDateString()
}

/** Host of the client's identifier URL: a name is self-declared, the host is not. */
function clientHost(clientId: string): string {
  try {
    return new URL(clientId).host
  } catch {
    return clientId
  }
}

export function ConnectedApps() {
  const [apps, setApps] = useState<ConnectedApp[] | null>(null)
  const [failed, setFailed] = useState(false)
  const [revoking, setRevoking] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setApps(await apiGet<ConnectedApp[]>('/api/me/connected-apps'))
      setFailed(false)
    } catch {
      setFailed(true)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const revoke = async (app: ConnectedApp) => {
    setRevoking(app.id)
    try {
      await apiDelete(`/api/me/connected-apps/${app.id}`)
      setApps((current) => (current ?? []).filter((a) => a.id !== app.id))
      toast.success(`${app.client_name} no longer has access`)
    } catch {
      toast.error(`Could not revoke ${app.client_name}`)
    } finally {
      setRevoking(null)
    }
  }

  if (failed) {
    return <p className="text-sm text-destructive">Could not load connected apps.</p>
  }
  if (apps === null) {
    return <p className="text-sm text-muted-foreground">Loading…</p>
  }
  if (apps.length === 0) {
    return <p className="text-sm text-muted-foreground">No connected apps.</p>
  }

  return (
    <ul className="divide-y rounded-md border">
      {apps.map((app) => (
        <li key={app.id} className="flex items-start justify-between gap-4 p-4">
          <div className="space-y-1">
            <p className="font-medium">
              {app.client_name}{' '}
              <span className="text-sm font-normal text-muted-foreground">({clientHost(app.client_id)})</span>
            </p>
            <ul className="text-sm text-muted-foreground">
              {app.scopes.map((scope) => (
                <li key={scope}>{describeScope(scope)}</li>
              ))}
            </ul>
            <p className="text-xs text-muted-foreground">
              Connected {formatDate(app.created_at)} · Last used {formatDate(app.last_used_at)}
            </p>
          </div>
          <Button
            variant="outline"
            size="sm"
            disabled={revoking === app.id}
            onClick={() => revoke(app)}
            aria-label={`Revoke ${app.client_name}`}
          >
            Revoke
          </Button>
        </li>
      ))}
    </ul>
  )
}
