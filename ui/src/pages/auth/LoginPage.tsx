import { useState, useEffect } from 'react'
import type { FormEvent } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { Input } from '../../components/ui/Input'
import { Button } from '../../components/ui/Button'
import { Banner } from '../../components/ui/Banner'
import { storeSession } from '../../lib/session'
import { clearNextPath, safeNextPath, storeNextPath } from '../../lib/nextPath'
import type { MeResponse } from '../../hooks/useMe'

interface AuthProviders {
  local: boolean
  oidc: boolean
}

const SSO_ERROR_MESSAGES: Record<string, string> = {
  not_provisioned: 'Your account has not been provisioned. Please contact your administrator.',
  domain_not_allowed: 'Your email domain is not authorized for SSO login.',
  sso_error: 'SSO authentication failed. Please try again.',
  invalid_state: 'Your SSO sign-in expired or was interrupted. Please try again.',
  missing_code: 'SSO sign-in did not complete. Please try again.',
  exchange_failed: 'SSO sign-in could not be completed. Please try again.',
  lookup_failed: 'SSO sign-in could not verify your account. Please try again.',
  provision_failed: 'Your account could not be set up. Please contact your administrator.',
  invalid_email: 'Your SSO account has no valid email address.',
  auth_failed: 'SSO authentication failed. Please try again.',
}

export default function LoginPage() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const [searchParams] = useSearchParams()

  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [providers, setProviders] = useState<AuthProviders | null>(null)

  // Surface any SSO error from the URL query string
  const ssoErrorParam = searchParams.get('error')
  const ssoError =
    ssoErrorParam !== null ? (SSO_ERROR_MESSAGES[ssoErrorParam] ?? null) : null

  useEffect(() => {
    fetch('/api/v1/auth/providers')
      .then((res) => {
        if (!res.ok) return
        return res.json() as Promise<AuthProviders>
      })
      .then((data) => {
        if (data !== undefined) setProviders(data)
      })
      .catch(() => {
        // Non-critical — if the endpoint fails we simply don't show the SSO button
      })
  }, [])

  async function handleSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    setError(null)
    setLoading(true)

    try {
      const res = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ email, password }),
      })

      if (!res.ok) {
        const body = await res.json().catch(() => ({ error: { message: res.statusText } }))
        setError((body as { error?: { message?: string } })?.error?.message ?? 'Login failed')
        return
      }

      const data = (await res.json()) as { token: string; expires_at: string; user: MeResponse }
      storeSession(data.token, data.expires_at)
      clearNextPath()
      // Start the session from an empty cache.
      queryClient.clear()
      queryClient.setQueryData(['me'], data.user)
      navigate(safeNextPath(searchParams.get('next')), { replace: true })
    } catch {
      setError('Unable to reach the server. Check your connection.')
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="min-h-screen flex items-center justify-center bg-bg-primary px-4">
      <div className="w-full max-w-sm bg-bg-secondary border border-border rounded-xl p-8">
        <div className="mb-8 text-center">
          <h1 className="text-3xl font-bold gradient-text">VoidLLM</h1>
          <p className="mt-2 text-sm text-text-tertiary">Sign in to your workspace</p>
        </div>

        {ssoError !== null && (
          <Banner variant="error" title={ssoError} className="mb-5" />
        )}

        <form onSubmit={(e) => void handleSubmit(e)} className="space-y-5">
          <Input
            label="Email"
            type="email"
            autoComplete="email"
            required
            value={email}
            onChange={(e) => setEmail(e.target.value)}
            placeholder="you@example.com"
          />

          <Input
            label="Password"
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="••••••••"
          />

          {error !== null && <Banner variant="error" title={error} />}

          <Button type="submit" loading={loading} fullWidth size="lg">
            Sign in
          </Button>
        </form>

        {providers?.oidc === true && (
          <>
            <div className="my-6 flex items-center gap-3">
              <div className="flex-1 h-px bg-bg-tertiary" />
              <span className="text-xs text-text-tertiary">or</span>
              <div className="flex-1 h-px bg-bg-tertiary" />
            </div>

            <a
              href="/api/v1/auth/oidc/login"
              className="block w-full"
              onClick={() => {
                const next = safeNextPath(searchParams.get('next'))
                if (next !== '/') storeNextPath(next)
              }}
            >
              <Button variant="secondary" fullWidth size="lg" type="button">
                Sign in with SSO
              </Button>
            </a>
          </>
        )}
      </div>
    </div>
  )
}
