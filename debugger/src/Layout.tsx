import { useEffect, useState, useCallback, useRef, type ReactNode } from 'react'
import {
  Header,
  HeaderName,
  HeaderGlobalBar,
  HeaderPanel,
  Content,
  Theme,
  Button,
  TextInput,
  Select,
  SelectItem,
  Heading,
  InlineNotification,
  Toggle,
  Tag,
} from '@carbon/react'
import { User, Settings, Add, Edit, TrashCan, Folder, ChevronDown } from '@carbon/icons-react'
import { Menu } from '@carbon/icons-react'
import { TOKEN_STORAGE_KEY, authToken, authHeaders, storedProject, rememberProject } from './api'
import Onboarding from './Onboarding'
import { LOCALES, useI18n, useT, type Locale } from './i18n'
import { useTheme } from './theme'
import { whoami, login as apiLogin, authMethods, authLogout, INTAKE_PROJECT_ID, type Whoami, type AuthMethods } from './kernelApi'
import ChannelsDialog from './ChannelsDialog'
import PasswordChangeDialog from './PasswordChangeDialog'
import UserFactsDialog from './UserFactsDialog'
import { FloatingComboBox } from './FloatingComboBox'
import AppModal from './Modal'
import { workspaceApi, type OrgUnit } from './workspaceApi'
import { observationApi, type ObservationEvent } from './observationApi'
import { flattenUnits } from './orgUnits'

const KERNEL_API = '/kernel-api'

export interface AppState {
  project: string
  setProject: (p: string) => void
  projectDefaultAgent?: string
  projectDefaultModel?: string
  refreshProjects: () => void
}

interface LayoutProps {
  children: (state: AppState) => ReactNode
  activePage: string
}

// Primary work surfaces — always visible in the header.
const NAV_ITEMS = [
  { path: '/workspace', label: 'nav.workspace' },
  // Team OS скрыт до готовности — вернуть вместе с роутом/рендером в App.tsx:
  // { path: '/teamos', label: 'nav.teamos' },
  // The system dashboard (docs/system-dashboard.md) is everyone's surface
  // now: «Мой день» is its first tab (the personal landing), the operational
  // tabs (activity/supervisor/users/usage) stay gated inside the page by
  // full_dashboard. No separate nav destination for the brief anymore.
  { path: '/dashboard', label: 'nav.dashboard' },
  { path: '/agents', label: 'nav.runs' },
  { path: '/inbound', label: 'nav.inbound' },
  // Knowledge explorer is the main research surface (docs/human-knowledge-
  // explorer.md §3.1); the semantic map lives in its «Карта» tab; its
  // operational counterpart lives inside the dashboard.
  { path: '/knowledge', label: 'nav.knowledge' },
  { path: '/artifacts', label: 'nav.artifacts' },
  { path: '/storage', label: 'nav.storage' },
  { path: '/experience', label: 'nav.timeline' },
  // The learning center (docs/ai-guided-onboarding-and-learning.md §12.4) is
  // NOT primary navigation: the mentor leads lessons contextually (the
  // LessonNudge floats on the pages they teach), and the full center lives
  // in the user menu.
]

// Dashboard tabs a route can point at (the manager surfaces live there —
// docs/temporality-organizational-operations-spec.md). Shared with the
// mentor's «where am I» line so it names the tab, not a bare route.
const DASHBOARD_TABS: Record<string, string> = {
  myday: 'dashboard.tab_myday',
  overview: 'dashboard.tab_overview',
  work: 'dashboard.tab_work',
  activity: 'dashboard.tab_activity',
  sagas: 'dashboard.tab_sagas',
  supervisor: 'dashboard.tab_supervisor',
  users: 'dashboard.tab_users',
  usage: 'dashboard.tab_usage',
}

/**
 * The menu path a route is reached by, as localized labels: primary nav →
 * [«Настройки», group, page]; a dashboard tab → [«Дашборд», tab]; the deep-link
 * org routes → the dashboard tab they fold into. Empty for unknown routes.
 *
 * The mentor's runner shows this so a cross-page lesson step answers «where
 * did it take me and how do I come back here on my own» — the active menu
 * item is invisible when the Settings dropdown is closed.
 */
export function sectionPathFor(pathname: string, search: string, t: (key: string) => string): string[] {
  const path = pathname.replace(/\/+$/, '') || '/'
  // Tabs first: /dashboard is itself a primary nav item, but a tab link is
  // addressed by its tab — the mentor should name the tab, not the shell.
  if (path === '/dashboard') {
    const tab = new URLSearchParams(search).get('tab') ?? ''
    const key = DASHBOARD_TABS[tab]
    if (key) return [t('nav.dashboard'), t(key)]
    return [t('nav.dashboard')]
  }
  const primary = NAV_ITEMS.find((item) => item.path === path)
  if (primary) return [t(primary.label)]
  for (const group of CONFIG_GROUPS) {
    const item = group.items.find((i) => i.path === path)
    if (item) return [t('nav.settings'), t(group.title), t(item.label)]
  }
  return []
}

// Configuration surfaces — grouped under the Settings dropdown. Groups are
// labels, not submenus: the whole list stays visible, headers just make it
// scannable (11 flat items stopped being one glance).
const CONFIG_GROUPS: { title: string; items: { path: string; label: string; adminOnly?: boolean }[] }[] = [
  {
    title: 'nav.group_agents',
    items: [
      { path: '/agent-config', label: 'nav.agents' },
      { path: '/teams', label: 'nav.teams' },
      { path: '/skills', label: 'nav.skills' },
      { path: '/triggers', label: 'nav.triggers' },
    ],
  },
  {
    title: 'nav.group_models',
    items: [
      { path: '/supervisor-model', label: 'nav.supervisor_model' },
      { path: '/harness', label: 'nav.harness' },
    ],
  },
  {
    title: 'nav.group_infra',
    items: [
      { path: '/providers', label: 'nav.providers' },
      { path: '/mcp', label: 'nav.mcp' },
      { path: '/sandbox', label: 'nav.sandbox' },
      { path: '/secrets', label: 'nav.secrets' },
      { path: '/execution-targets', label: 'nav.execution_targets' },
      { path: '/channels', label: 'nav.channels', adminOnly: true },
      { path: '/backup', label: 'nav.backup', adminOnly: true },
    ],
  },
  // Organization operations (docs/temporality-organizational-operations-
  // spec.md): all three manager surfaces — work board, activity feed and
  // awareness flow — live in the DASHBOARD as tabs (the control tower for
  // actual work). Nothing here: operational views are not configuration.
  // The /org/* routes remain for deep links only.
  {
    title: 'nav.group_org',
    items: [
      { path: '/users', label: 'nav.users' },
      { path: '/org', label: 'nav.org', adminOnly: true },
    ],
  },
]

interface Project {
  id: string
  name: string
  description: string
  default_agent_id?: string
  default_model?: string
  org_units?: string[]
  intake_enabled?: boolean
}

interface ProjectMember {
  user_id: string
  role: string
}

// Shared login form: password-first (the familiar path), with the raw API
// token kept as a secondary mode for service accounts and recovery.
interface LoginFieldsProps {
  mode: 'password' | 'token'
  onModeChange: (mode: 'password' | 'token') => void
  loginName: string
  onLoginNameChange: (v: string) => void
  loginPassword: string
  onLoginPasswordChange: (v: string) => void
  token: string
  onTokenChange: (v: string) => void
  busy: boolean
  error: string
  fullWidth?: boolean
  onSubmitPassword: () => void
  onSubmitToken: () => void
}

function LoginFields(props: LoginFieldsProps) {
  const t = useT()
  const enterSubmit = (handler: () => void) => (e: React.KeyboardEvent<HTMLInputElement>) => { if (e.key === 'Enter') handler() }
  return (
    <>
      <div style={{ display: 'flex', gap: '0.25rem', marginBottom: '1rem', background: 'var(--tm-surface-2)', borderRadius: 'var(--tm-radius-sm)', padding: '0.2rem' }}>
        {(['password', 'token'] as const).map((mode) => (
          <button
            key={mode}
            type="button"
            onClick={() => props.onModeChange(mode)}
            style={{
              flex: 1, padding: '0.4rem 0.5rem', cursor: 'pointer', fontSize: '0.8rem',
              border: 'none', borderRadius: 'calc(var(--tm-radius-sm) - 2px)',
              background: props.mode === mode ? 'var(--tm-elevated)' : 'transparent',
              color: props.mode === mode ? 'var(--tm-text)' : 'var(--tm-text-3)',
              fontWeight: props.mode === mode ? 500 : 400,
            }}
          >
            {mode === 'password' ? (t('login.mode_password') ?? 'Password') : (t('login.mode_token') ?? 'API token')}
          </button>
        ))}
      </div>
      {props.mode === 'password' ? (
        <>
          <TextInput
            id="login-name"
            labelText={t('login.username') ?? 'Name or email'}
            value={props.loginName}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => props.onLoginNameChange(e.target.value)}
            placeholder={t('login.username_placeholder') ?? 'ruslan or ruslan@example.com'}
            onKeyDown={enterSubmit(props.onSubmitPassword)}
            style={{ marginBottom: '0.75rem' }}
            autoFocus
          />
          <TextInput
            id="login-password"
            labelText={t('login.password') ?? 'Password'}
            type="password"
            value={props.loginPassword}
            onChange={(e: React.ChangeEvent<HTMLInputElement>) => props.onLoginPasswordChange(e.target.value)}
            placeholder="••••••••"
            onKeyDown={enterSubmit(props.onSubmitPassword)}
            style={{ marginBottom: '0.75rem' }}
          />
        </>
      ) : (
        <TextInput
          id="login-api-token"
          labelText={t('login.token') ?? 'API Token'}
          type="password"
          value={props.token}
          onChange={(e: React.ChangeEvent<HTMLInputElement>) => props.onTokenChange(e.target.value)}
          placeholder={t('login.placeholder') ?? 'Enter your bearer token'}
          onKeyDown={enterSubmit(props.onSubmitToken)}
          style={{ marginBottom: '0.75rem' }}
        />
      )}
      {props.error && <InlineNotification kind="error" title={t('common.error') ?? 'Error'} subtitle={props.error} hideCloseButton lowContrast style={{ marginBottom: '0.75rem' }} />}
      <Button
        onClick={props.mode === 'password' ? props.onSubmitPassword : props.onSubmitToken}
        disabled={props.busy || (props.mode === 'password' ? !(props.loginName.trim() && props.loginPassword) : !props.token.trim())}
        style={props.fullWidth ? { width: '100%' } : undefined}
      >
        {props.busy ? (t('login.signing_in') ?? 'Signing in…') : (t('action.login') ?? 'Sign in')}
      </Button>
    </>
  )
}

export default function Layout({ children, activePage }: LayoutProps) {
  // URL param wins (deep links like /agents?project=intake&run=… from the
  // Inbox), then the remembered choice, then the project list fallback.
  const params = new URLSearchParams(window.location.search)
  const [project, setProject] = useState(params.get('project') ?? storedProject())
  const [projects, setProjects] = useState<Project[]>([])
  const [allAgents, setAllAgents] = useState<{ id: string; name: string }[]>([])
  const [showProjectPanel, setShowProjectPanel] = useState(false)
  const [showNewProject, setShowNewProject] = useState(false)
  const [showLogin, setShowLogin] = useState(false)
  const [mobileNavOpen, setMobileNavOpen] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState<string | null>(null)
  const [identity, setIdentity] = useState<Whoami | null>(null)
  // whoami answered 401: the gate is on (KERNEL_AUTH_TOKENS or an existing
  // user) — the login screen applies, with a hint for fresh installs.
  const [authRequired, setAuthRequired] = useState(false)
  const [sso, setSso] = useState<AuthMethods | null>(null)
  const [showUserMenu, setShowUserMenu] = useState(false)
  const [showConfigMenu, setShowConfigMenu] = useState(false)
  // Click-outside closes whichever header dropdown is open (settings menu,
  // project panel, user menu). Each container keeps its own toggle: clicks
  // inside a container never reach this branch.
  const configMenuRef = useRef<HTMLDivElement>(null)
  const projectPanelRef = useRef<HTMLDivElement>(null)
  const userMenuRef = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null
      if (!target) return
      if (!configMenuRef.current?.contains(target)) setShowConfigMenu(false)
      if (!projectPanelRef.current?.contains(target)) setShowProjectPanel(false)
      if (!userMenuRef.current?.contains(target)) setShowUserMenu(false)
    }
    document.addEventListener('pointerdown', onPointerDown)
    return () => document.removeEventListener('pointerdown', onPointerDown)
  }, [])
  const [showChannels, setShowChannels] = useState(false)
  const [showFacts, setShowFacts] = useState(false)
  const [showPasswordChange, setShowPasswordChange] = useState(false)
  const { locale, setLocale, t } = useI18n()
  const { theme, setTheme, resolved } = useTheme()
  const [token, setToken] = useState(authToken() ?? '')
  const [loggedIn, setLoggedIn] = useState(!!authToken())
  const [loginMode, setLoginMode] = useState<'password' | 'token'>('password')
  const [loginName, setLoginName] = useState('')
  const [loginPassword, setLoginPassword] = useState('')
  const [loginBusy, setLoginBusy] = useState(false)
  const [loginError, setLoginError] = useState('')

  // Project management
  const [editProject, setEditProject] = useState<Project | null>(null)
  const [newProjectName, setNewProjectName] = useState('')
  // The project id is its OWN field: binding it to newProjectName made the ID
  // and the Name overwrite each other («rnd» typed into the ID became the
  // name's draft and vice versa). Until the user edits the ID by hand, a slug
  // of the name suggests itself.
  const [newProjectID, setNewProjectID] = useState('')
  const [newProjectIDTouched, setNewProjectIDTouched] = useState(false)
  const [newProjectDesc, setNewProjectDesc] = useState('')
  const [newProjectOrgUnits, setNewProjectOrgUnits] = useState<string[]>([])
  const [allUsers, setAllUsers] = useState<{ id: string; name: string }[]>([])
  // Org units for the project dialog (unit tree, indented for the checklist).
  const [orgFlat, setOrgFlat] = useState<{ unit: OrgUnit; depth: number }[]>([])
  // Explicit project members (docs/org-structure.md §16): loaded list vs the
  // dialog draft — the diff is synced through the members API on save.
  const [projectMembers, setProjectMembers] = useState<ProjectMember[]>([])
  const [memberDraft, setMemberDraft] = useState<ProjectMember[]>([])
  const [newMemberUser, setNewMemberUser] = useState('')
  const [newMemberRole, setNewMemberRole] = useState('viewer')

  // Pending approvals badge (for Runs tab)
  const [pendingApprovals, setPendingApprovals] = useState(0)
  // Artifact approvals inbox (the artifacts page's «На моём согласовании»):
  // the nav badge — the user lands on the artifacts tab and sees the queue
  // count before opening the page.
  const [artifactInboxCount, setArtifactInboxCount] = useState(0)
  // Onboarding mode: projects finished loading and none exist — the wizard
  // owns the screen, so navigation and the project selector stay hidden. The
  // system intake project is bootstrapped on every install and must not count
  // as a user project here, or a fresh install would skip the wizard.
  const [projectsLoaded, setProjectsLoaded] = useState(false)
  // Incident 2026-10-21 (F5/D3, spec R3): a failed project load used to be
  // swallowed into a silently empty selector — now it is a visible state with
  // a Retry button; a successful load clears it.
  const [projectsError, setProjectsError] = useState<string | null>(null)
  const onboarding = projectsLoaded && !projects.some((p) => p.id !== INTAKE_PROJECT_ID)

  useEffect(() => {
    if (!authToken()) return
    // Busy guard: one poll in flight at a time — a hung batch must not stack
    // with the next tick's (the observation timeout below bounds each batch).
    let polling = false
    const poll = async () => {
      if (polling) return
      polling = true
      try {
        // Count unresolved approval requests and open questions in this project.
        // ONE journal query with an any-of types filter (the old version fired
        // 6-8 separate scans per poll — every open tab, every 30 seconds).
        // Through observationApi so each call carries the client deadline —
        // raw fetch used to pin the poll's sockets forever on a slow journal.
        const collectOpen = async (types: string[]): Promise<string[]> => {
          const ids: string[] = []
          const page = await observationApi.events(project || undefined, undefined, undefined, undefined, { types, limit: 200 }).catch(() => ({ events: [] as ObservationEvent[], count: 0 }))
          for (const ev of page.events ?? []) {
            if (typeof ev.data?.operation_id === 'string') ids.push(ev.data.operation_id)
          }
          return ids
        }
        // Open agent questions come from the human_request entity (§28) — the
        // list endpoint lazily expires stale rows. Cross-project by default:
        // the unscoped listing is server-side scoped to the caller's visible
        // projects (docs/activity-scoping.md §5), so the badge lights up for
        // asks from any visible project. Older kernels without the endpoint
        // fall back to the combined events query.
        let openQuestions = 0
        try {
          const data = await workspaceApi.listHumanRequests({ onlyOpen: true, workflowOnly: true })
          openQuestions = (data.requests ?? []).length
        } catch {
          const asked = await collectOpen(['human.requested'])
          if (asked.length > 0) {
            const answered = new Set<string>()
            for (const id of await collectOpen(['human.answered', 'human.cancelled', 'human.timed_out'])) answered.add(id)
            openQuestions = asked.filter((id) => !answered.has(id)).length
          }
        }
        // Tool approvals are not human_request rows — they still live in events.
        const requestedApproval = await collectOpen(['approval.requested'])
        let openApprovals = 0
        if (requestedApproval.length > 0) {
          const ended = new Set<string>()
          for (const id of await collectOpen(['approval.granted', 'approval.rejected', 'approval.timed_out'])) ended.add(id)
          openApprovals = requestedApproval.filter((id) => !ended.has(id)).length
        }
        setPendingApprovals(openQuestions + openApprovals)
        // The artifact approvals inbox is server-matched (role, org structure,
        // personal) — same number the artifacts tab badge shows. Best-effort:
        // a missing/failing endpoint just hides the badge.
        try {
          const inbox = await workspaceApi.artifactInbox()
          setArtifactInboxCount((inbox.entries ?? []).length)
        } catch { setArtifactInboxCount(0) }
      } catch { /* ignore */ } finally { polling = false }
    }
    void poll()
    const timer = window.setInterval(poll, 30000)
    return () => window.clearInterval(timer)
  }, [project])

  const loadProjects = useCallback(async (): Promise<Project[] | null> => {
    try {
      const resp = await fetch('/kernel-api/v1/workspace/projects', { headers: { ...authHeaders() } })
      if (resp.ok) {
        const data = await resp.json()
        const list: Project[] = data.projects ?? []
        setProjectsError(null)
        setProjects(list)
        setProject((current) => {
          // "" is the explicit All-projects filter (docs/activity-scoping.md
          // §7) — a valid state to keep, not a missing choice to replace.
          if (current === '' || (current && list.some((p) => p.id === current))) {
            // The system intake project is not a landing target: a stored
            // intake selection (pre-fix localStorage) quietly scopes every
            // page to a project with no user-facing operations. A URL-pinned
            // intake (Входящие deeplinking into intake runs) is navigation and
            // stays; an explicit in-session pick stays until reload too —
            // only the persisted/default landing state moves to a real project.
            if (current === INTAKE_PROJECT_ID && new URLSearchParams(window.location.search).get('project') !== INTAKE_PROJECT_ID) {
              const realNow = list.find((p) => p.id !== INTAKE_PROJECT_ID)
              if (realNow) return realNow.id
            }
            return current
          }
          // Fallback prefers a real project: intake is the system project —
          // it has no user-facing operations, so landing there after a fresh
          // load is noise. Only an install with nothing but intake stays on it
          // (and then onboarding owns the screen anyway).
          const real = list.find((p) => p.id !== INTAKE_PROJECT_ID)
          return real?.id ?? list[0]?.id ?? ''
        })
        return list
      }
      // Incident 2026-10-21 (R3): a non-OK answer surfaces as an error state
      // instead of a silently empty selector.
      setProjectsError(`HTTP ${resp.status}`)
    } catch (e) {
      setProjectsError(e instanceof Error && e.message ? e.message : 'network error')
    }
    // null marks a FAILED load — distinct from a legitimately empty list, so
    // the caller never mistakes «could not ask» for «there are none».
    return null
  }, [])

  // A failed load must NOT count as loaded: projectsLoaded gates the
  // onboarding wizard, and flipping it on an error showed the first-run
  // wizard to an existing install whose page happened to open mid-deploy.
  useEffect(() => { void loadProjects().then((list) => { if (list) setProjectsLoaded(true) }) }, [loadProjects])

  // Self-healing: while the project list stands in its error state, retry on
  // a slow poll; the first success clears the banner and refills the
  // selector. A tab opened mid-deploy (or left open through one) heals by
  // itself — it never had to know the difference between «no projects» and
  // «could not ask».
  useEffect(() => {
    if (!projectsError) return
    const timer = window.setInterval(() => { void loadProjects() }, 5000)
    return () => window.clearInterval(timer)
  }, [projectsError, loadProjects])
  // Client-side navigation (pushState + popstate, e.g. the Inbox opening an
  // intake run) must update the project too: Layout's initializer runs once,
  // so without this sync the deep-linked page would query the wrong project.
  useEffect(() => {
    const sync = () => {
      const fromURL = new URLSearchParams(window.location.search).get('project')
      if (fromURL) setProject((current) => (current === fromURL ? current : fromURL))
    }
    sync()
    window.addEventListener('popstate', sync)
    return () => window.removeEventListener('popstate', sync)
  }, [])
  // The user's explicit choice outlives the tab: picking a project once must
  // not be undone by the next page load falling back to the list default.
  // Deep-link syncing above deliberately does NOT persist — arriving at the
  // system intake project via a link is navigation, not a preference.
  const selectProject = useCallback((id: string) => {
    setProject(id)
    rememberProject(id)
  }, [])
  useEffect(() => {
    void whoami().then((id) => {
      setIdentity(id)
      // Any 200 means the gate let the request through: a tokenless fresh
      // install (anonymous admin) or a live cookie session from the OIDC
      // callback (docs/auth-federation.md §5) — either way the login screen
      // has nothing to offer.
      setLoggedIn(true)
    }).catch((e: unknown) => {
      // A 401 means the gate is ON (env tokens or an existing user) and the
      // caller holds no valid token: show the login screen — not the splash,
      // which would otherwise hang forever — with a hint naming the env knob
      // that turned authentication on for a fresh install.
      if (e instanceof Error && e.message.startsWith('401')) setAuthRequired(true)
    })
  }, [])

  useEffect(() => {
    // Login-screen decoration: the SSO button appears only when the kernel
    // has a live IdP config. Failures leave the plain local form — a kernel
    // without the federation surface still logs in.
    if (!loggedIn) void authMethods().then(setSso).catch(() => {})
  }, [loggedIn])

  useEffect(() => {
    const loadAgents = async () => {
      try {
        const resp = await fetch('/kernel-api/v1/workspace/agents', { headers: { ...authHeaders() } })
        if (resp.ok) { const data = await resp.json(); setAllAgents(data.agents ?? []) }
      } catch { /* ignore */ }
    }
    void loadAgents()
  }, [])

  useEffect(() => {
    const loadUsers = async () => {
      try {
        const resp = await fetch('/kernel-api/v1/workspace/users', { headers: { ...authHeaders() } })
        if (resp.ok) { const data = await resp.json(); setAllUsers(data.users ?? []) }
      } catch { /* ignore */ }
    }
    void loadUsers()
  }, [])

  useEffect(() => {
    // Older kernels may not expose org endpoints — the dialog degrades to a
    // hidden org section.
    void workspaceApi.listOrgUnits()
      .then((data) => setOrgFlat(flattenUnits(data.units ?? [])))
      .catch(() => {})
  }, [])

  const navigate = (path: string) => {
    window.history.pushState(null, '', path)
    window.dispatchEvent(new PopStateEvent('popstate'))
  }

  useEffect(() => {
    const p = new URLSearchParams(window.location.search)
    p.set('project', project)
    window.history.replaceState(null, '', `${window.location.pathname}?${p}`)
  }, [project])

  // Login
  const doLogin = () => {
    const t = token.trim()
    if (!t) return
    localStorage.setItem(TOKEN_STORAGE_KEY, t)
    setLoggedIn(true)
    setShowLogin(false)
    window.location.reload()
  }

  // Password login: the kernel verifies the bcrypt hash and returns the
  // user's bearer token, which then lives in localStorage like a pasted one.
  const doPasswordLogin = () => {
    const name = loginName.trim()
    if (!name || !loginPassword || loginBusy) return
    setLoginBusy(true)
    setLoginError('')
    void (async () => {
      try {
        const result = await apiLogin(name, loginPassword)
        localStorage.setItem(TOKEN_STORAGE_KEY, result.token)
        setLoggedIn(true)
        setShowLogin(false)
        window.location.reload()
      } catch (e) {
        const text = e instanceof Error ? e.message : 'Request failed'
        setLoginError(text.startsWith('401') ? (t('login.invalid') ?? 'Invalid login or password') : text)
      } finally {
        setLoginBusy(false)
      }
    })()
  }

  const doLogout = () => {
    // Drop the server-side session first so the cookie dies together with
    // the tab; a stale bearer token in localStorage goes next. Best effort:
    // reload clears the client either way.
    void authLogout().catch(() => {}).finally(() => {
      localStorage.removeItem(TOKEN_STORAGE_KEY)
      setLoggedIn(false)
      setToken('')
      window.location.reload()
    })
  }

  // Project CRUD
  const loadProjectMembers = async (id: string) => {
    try {
      const resp = await fetch(`/kernel-api/v1/workspace/projects/${id}/members`, { headers: { ...authHeaders() } })
      if (resp.ok) {
        const data = await resp.json()
        const members: ProjectMember[] = data.members ?? []
        setProjectMembers(members)
        setMemberDraft(members)
        return
      }
    } catch { /* ignore */ }
    setProjectMembers([])
    setMemberDraft([])
  }

  const openEditProject = (p: Project) => {
    setEditProject(p)
    setShowProjectPanel(false)
    void loadProjectMembers(p.id)
  }

  const [savingProject, setSavingProject] = useState(false)
  const [projectFormError, setProjectFormError] = useState('')
  const saveProject = async () => {
    const id = editProject?.id ?? newProjectID.trim().toLowerCase().replace(/\s+/g, '-')
    const body = {
      id,
      name: editProject ? editProject.name : newProjectName.trim(),
      description: editProject ? editProject.description : newProjectDesc.trim(),
      default_agent_id: editProject?.default_agent_id ?? '',
      default_model: editProject?.default_model ?? '',
      org_units: editProject ? (editProject.org_units ?? []) : newProjectOrgUnits,
      intake_enabled: editProject ? !!editProject.intake_enabled : false,
    }
    const url = editProject ? `/kernel-api/v1/workspace/projects/${id}` : '/kernel-api/v1/workspace/projects'
    const method = editProject ? 'PUT' : 'POST'
    setSavingProject(true); setProjectFormError('')
    try {
      const response = await fetch(url, { method, headers: { 'Content-Type': 'application/json', ...authHeaders() }, body: JSON.stringify(body) })
      // The kernel provisioned the project — but the response also carries
      // validation errors (bad id, duplicate): those must keep the form open
      // with the reason visible, not silently swallow the user's input.
      if (!response.ok) {
        let detail = `HTTP ${response.status}`
        try { detail = (await response.json()).error ?? detail } catch { /* non-json body */ }
        setProjectFormError(detail)
        return
      }
      // Sync explicit membership: diff the loaded list against the draft.
      if (editProject) {
        const before = new Map(projectMembers.map((m) => [m.user_id, m.role]))
        const after = new Map(memberDraft.map((m) => [m.user_id, m.role]))
        for (const [uid, role] of after) {
          if (before.get(uid) !== role) {
            await fetch(`/kernel-api/v1/workspace/projects/${id}/members`, { method: 'POST', headers: { 'Content-Type': 'application/json', ...authHeaders() }, body: JSON.stringify({ user_id: uid, role }) })
          }
        }
        for (const uid of before.keys()) {
          if (!after.has(uid)) {
            await fetch(`/kernel-api/v1/workspace/projects/${id}/members/${uid}`, { method: 'DELETE', headers: { ...authHeaders() } })
          }
        }
      }
      const created = await loadProjects()
      // A new project becomes the working context immediately: the user
      // created it to work in it, not to hunt for it in the picker.
      if (!editProject && id) selectProject(id)
      setEditProject(null); setShowNewProject(false); setNewProjectName(''); setNewProjectID(''); setNewProjectIDTouched(false); setNewProjectDesc(''); setNewProjectOrgUnits([])
      setProjectMembers([]); setMemberDraft([]); setNewMemberUser(''); setNewMemberRole('viewer')
    } catch (failure) {
      setProjectFormError(failure instanceof Error ? failure.message : 'Request failed')
    } finally {
      setSavingProject(false)
    }
  }

  const deleteProject = async (id: string) => {
    await fetch(`/kernel-api/v1/workspace/projects/${id}`, { method: 'DELETE', headers: { ...authHeaders() } })
    if (project === id) selectProject(projects.find((p) => p.id !== id && p.id !== INTAKE_PROJECT_ID)?.id ?? projects.find((p) => p.id !== id)?.id ?? '')
    void loadProjects()
  }

  // The dashboard gates its own operational tabs by full_dashboard; the nav
  // item is always visible for everyone.
  const navItems = NAV_ITEMS

  return (
    <Theme theme={resolved === 'light' ? 'g10' : 'g100'}>
      <Header aria-label="Temporality">
        <HeaderName href="/workspace" prefix="" onClick={(e: React.MouseEvent) => { e.preventDefault(); navigate('/workspace') }}>
          <img src="/temporality.svg" alt="" style={{ height: '20px', width: 'auto', marginRight: '0.5rem', verticalAlign: 'middle' }} />
          Temporality
        </HeaderName>

        {/* Desktop nav — hidden below 1100px, and during onboarding */}
        {!onboarding && (
        <nav className="header-nav-desktop" aria-label="Main navigation">
          {navItems.map(({ path, label }) => (
            <a
              key={path}
              href={path}
              className={`header-nav-link ${activePage === path.slice(1) ? 'active' : ''}`}
              onClick={(e: React.MouseEvent) => { e.preventDefault(); navigate(path) }}
            >
              {t(label)}
              {path === '/agents' && pendingApprovals > 0 && (
                <span className="nav-badge" style={{ background: '#e6b85c' }}>{pendingApprovals}</span>
              )}
              {path === '/artifacts' && artifactInboxCount > 0 && (
                <span className="nav-badge" style={{ background: '#e6b85c' }}>{artifactInboxCount}</span>
              )}
            </a>
          ))}
          <div className="header-config-dropdown" ref={configMenuRef}>
            <button
              className={`header-nav-link ${CONFIG_GROUPS.some((g) => g.items.some((i) => activePage === i.path.slice(1))) ? 'active' : ''}`}
              onClick={() => setShowConfigMenu(!showConfigMenu)}
            >
              {t('nav.settings') ?? 'Settings'}
              <ChevronDown size={14} className="chevron-flip" data-open={showConfigMenu ? 'true' : 'false'} style={{ color: 'var(--tm-text-3)', flexShrink: 0 }} />
            </button>
            {showConfigMenu && (
              <div className="header-config-menu">
                {CONFIG_GROUPS.map(({ title, items }) => {
                  const visible = items.filter((i) => !i.adminOnly || identity?.role === 'admin')
                  if (visible.length === 0) return null
                  return (
                    <div key={title} className="header-config-group">
                      <div className="header-config-group-title">{t(title)}</div>
                      {visible.map(({ path, label }) => (
                        <a
                          key={path}
                          href={path}
                          className={`header-config-link ${activePage === path.slice(1) ? 'active' : ''}`}
                          onClick={(e: React.MouseEvent) => { e.preventDefault(); navigate(path); setShowConfigMenu(false) }}
                        >
                          {t(label)}
                        </a>
                      ))}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </nav>
        )}

        {/* Mobile hamburger — visible below 1100px, hidden during onboarding */}
        {!onboarding && (
        <button
          className="header-hamburger"
          onClick={() => setMobileNavOpen(!mobileNavOpen)}
          aria-label="Toggle navigation"
        >
          <Menu size={20} />
        </button>
        )}

        <HeaderGlobalBar>
          {/* Incident 2026-10-21 (spec R3): a failed project load must be
              visible with a Retry, not a silently empty selector. Deliberately
              not gated on onboarding: an error leaves the list empty, which is
              exactly the state that would otherwise hide the selector. */}
          {projectsError && (
            <div role="alert" style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginRight: '0.5rem', padding: '0.25rem 0.6rem', border: '1px solid #da1e28', borderRadius: 'var(--tm-radius-sm)', background: 'rgba(214, 48, 49, 0.15)' }}>
              <span style={{ color: '#ffb4ab', fontSize: 'var(--tm-text-sm)' }}>Failed to load projects: {projectsError}</span>
              <Button size="sm" onClick={() => { void loadProjects() }}>Retry</Button>
            </div>
          )}
          {/* Project selector — hidden during onboarding */}
          {!onboarding && (
          <div style={{ position: 'relative', marginRight: '0.5rem' }} ref={projectPanelRef}>
            <button
              onClick={() => { setShowProjectPanel(!showProjectPanel); if (!showProjectPanel) { setShowUserMenu(false); setShowConfigMenu(false) } }}
              style={{
                display: 'flex', alignItems: 'center', gap: '0.4rem',
                background: showProjectPanel ? 'rgba(255,255,255,0.08)' : 'transparent',
                border: '1px solid var(--tm-border)', borderRadius: 'var(--tm-radius-sm)',
                padding: '0.3rem 0.6rem', cursor: 'pointer',
                color: 'var(--tm-text)', fontSize: 'var(--tm-text-sm)',
                fontFamily: 'var(--tm-font)',
              }}
            >
              <Folder size={14} style={{ color: 'rgba(255,255,255,0.6)' }} />
              {/* The display name, not the raw id: the header is what the user
                  reads; ids live in the project panel and deep links. */}
              <span style={{ color: '#fff' }}>{project ? (projects.find((p) => p.id === project)?.name || project) : (t('projects.all') ?? 'All projects')}</span>
              <ChevronDown size={14} className="chevron-flip" data-open={showProjectPanel ? 'true' : 'false'} style={{ color: 'rgba(255,255,255,0.5)', flexShrink: 0 }} />
            </button>
            {showProjectPanel && (
              <HeaderPanel expanded>
                <div style={{ padding: '0.5rem' }}>
                  <div style={{ fontSize: '0.75rem', color: 'var(--tm-muted)', padding: '0.5rem 0.5rem 0.25rem', fontWeight: 600, letterSpacing: '0.05em', textTransform: 'uppercase' }}>{t('projects.title')}</div>
                  <div style={{ display: 'grid', gap: '1px' }}>
                    {/* All projects: the project selector is a filter, not a
                        mode (docs/activity-scoping.md §7) — the empty filter
                        lists runs/triggers/operations across every project
                        the caller may see. Pinned first: it is the stable
                        default, not another project in the list. */}
                    <div
                      onClick={() => { selectProject(''); setShowProjectPanel(false) }}
                      style={{ display: 'grid', gridTemplateColumns: '1fr auto', alignItems: 'center', padding: '0.5rem 0.5rem', cursor: 'pointer', background: project === '' ? 'var(--tm-elevated)' : 'transparent', borderRadius: '4px', minWidth: 0 }}
                    >
                      <div style={{ minWidth: 0, display: 'flex', alignItems: 'center', gap: '0.35rem', color: 'var(--tm-text)' }}>
                        <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{t('projects.all') ?? 'All projects'}</span>
                      </div>
                      <div style={{ display: 'flex', gap: '0.25rem', flexShrink: 0, fontSize: '0.65rem', color: 'var(--tm-muted)' }}>{t('projects.all_hint') ?? ''}</div>
                    </div>
                    {/* Real projects first. The system intake project goes
                        last, tagged: it hosts the intake pipeline, not user
                        work, and must never be the default — but its runs
                        (webhook/intake trajectories) stay browsable, because
                        hiding it completely made them unreachable: deep links
                        require a configured UI URL the operator may not have. */}
                    {[...projects.filter((p) => p.id !== INTAKE_PROJECT_ID), ...projects.filter((p) => p.id === INTAKE_PROJECT_ID)].map((p) => {
                      const defaultAgent = allAgents.find((a) => a.id === p.default_agent_id)
                      const isSystem = p.id === INTAKE_PROJECT_ID
                      return (
                        <div
                          key={p.id}
                          onClick={() => { selectProject(p.id); setShowProjectPanel(false) }}
                          style={{ display: 'grid', gridTemplateColumns: '1fr auto', alignItems: 'center', padding: '0.5rem 0.5rem', cursor: 'pointer', background: p.id === project ? 'var(--tm-elevated)' : 'transparent', borderRadius: '4px', minWidth: 0 }}
                        >
                          <div style={{ minWidth: 0 }}>
                            <div style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', display: 'flex', alignItems: 'center', gap: '0.35rem', color: isSystem ? 'var(--tm-muted)' : undefined }}>
                              <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{p.name}</span>
                              {isSystem && <Tag size="sm" type="gray">{t('projects.system_tag') ?? 'system'}</Tag>}
                            </div>
                            {(defaultAgent || p.default_model) && (
                              <div style={{ fontSize: '0.65rem', color: 'var(--tm-muted)', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', marginTop: '1px' }}>
                                {defaultAgent ? defaultAgent.name : 'no agent'}{p.default_model ? ` · ${p.default_model}` : ''}
                              </div>
                            )}
                          </div>
                          <div style={{ display: 'flex', gap: '0.25rem', flexShrink: 0 }}>
                            {/* PUT project (fields + members diff) is RoleWriter,
                                DELETE project RoleOperator — hide for a reader. */}
                            {!isSystem && identity && ['writer', 'operator', 'admin'].includes(identity.role) && (
                              <Button size="sm" kind="ghost" hasIconOnly renderIcon={Edit} iconDescription="Edit" onClick={(e: React.MouseEvent) => { e.stopPropagation(); openEditProject(p) }} />
                            )}
                            {!isSystem && identity && ['operator', 'admin'].includes(identity.role) && (
                              <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription="Delete" onClick={(e: React.MouseEvent) => { e.stopPropagation(); setConfirmDelete(p.id) }} />
                            )}
                          </div>
                        </div>
                      )
                    })}
                    {/* POST projects is RoleWriter — a reader cannot create. */}
                    {identity && ['writer', 'operator', 'admin'].includes(identity.role) && (
                      <div
                        onClick={() => { setNewProjectName(''); setNewProjectID(''); setNewProjectIDTouched(false); setNewProjectDesc(''); setNewProjectOrgUnits([]); setShowProjectPanel(false); setShowNewProject(true) }}
                        style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', padding: '0.5rem 0.5rem', cursor: 'pointer', color: 'var(--tm-teal)', borderRadius: '4px' }}
                      >
                        <Add size={20} /> {t('new.project')}
                      </div>
                    )}
                  </div>
                </div>
              </HeaderPanel>
            )}
          </div>
          )}
          {/* User menu */}
          <div style={{ position: 'relative', marginRight: '0.5rem' }} ref={userMenuRef}>
            <button
              onClick={() => { setShowUserMenu(!showUserMenu); if (!showUserMenu) { setShowProjectPanel(false); setShowConfigMenu(false) } }}
              style={{
                display: 'flex', alignItems: 'center', gap: '0.4rem',
                background: showUserMenu ? 'rgba(255,255,255,0.08)' : 'transparent',
                border: '1px solid var(--tm-border)', borderRadius: 'var(--tm-radius-sm)',
                padding: '0.3rem 0.6rem', cursor: 'pointer',
                color: 'var(--tm-text)', fontSize: 'var(--tm-text-sm)',
                fontFamily: 'var(--tm-font)',
              }}
            >
              <User size={14} />
              <span style={{ color: '#fff' }}>{identity?.subject ?? 'User'}</span>
              {identity?.role && <span style={{ fontSize: '0.65rem', color: 'rgba(255,255,255,0.55)' }}>{identity.role}</span>}
              <ChevronDown size={14} className="chevron-flip" data-open={showUserMenu ? 'true' : 'false'} style={{ color: 'rgba(255,255,255,0.5)', flexShrink: 0 }} />
            </button>
            {showUserMenu && (
              <HeaderPanel expanded>
                <div style={{ padding: '0.75rem', minWidth: '180px' }}>
                  {identity && (
                    <div style={{ marginBottom: '0.5rem', paddingBottom: '0.5rem', borderBottom: '1px solid var(--tm-border)' }}>
                      <div style={{ fontSize: '0.8rem', fontWeight: 500 }}>{identity.subject}</div>
                    </div>
                  )}
                  <div style={{ padding: '0.4rem 0.5rem', fontSize: '0.7rem', color: 'var(--tm-muted)', marginTop: '0.25rem', borderTop: '1px solid var(--tm-border)', paddingTop: '0.5rem', fontWeight: 600, letterSpacing: '0.04em', textTransform: 'uppercase' }}>{t('settings.language') ?? 'Language'}</div>
                  {Object.entries(LOCALES).map(([opt, meta]) => (
                    <div key={opt} onClick={() => { setLocale(opt as Locale); setShowUserMenu(false) }} style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: locale === opt ? 'var(--tm-amber)' : 'var(--tm-text-2)', fontWeight: locale === opt ? 500 : 400, display: 'flex', alignItems: 'center', gap: '0.4rem' }} onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')} onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}>
                      <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }}>{locale === opt ? '✓' : ''}</span>{meta.name}
                    </div>
                  ))}
                  <div style={{ padding: '0.4rem 0.5rem', fontSize: '0.7rem', color: 'var(--tm-muted)', marginTop: '0.25rem', borderTop: '1px solid var(--tm-border)', paddingTop: '0.5rem', fontWeight: 600, letterSpacing: '0.04em', textTransform: 'uppercase' }}>{t('settings.theme') ?? 'Theme'}</div>
                  {(['light', 'dark', 'system'] as const).map((opt) => (
                    <div key={opt} onClick={() => { setTheme(opt); setShowUserMenu(false) }} style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: theme === opt ? 'var(--tm-amber)' : 'var(--tm-text-2)', fontWeight: theme === opt ? 500 : 400, display: 'flex', alignItems: 'center', gap: '0.4rem' }} onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')} onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}>
                      <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }}>{theme === opt ? '✓' : ''}</span>{opt === 'light' ? (t('settings.light') ?? 'Light') : opt === 'dark' ? (t('settings.dark') ?? 'Dark') : (t('settings.system') ?? 'System')}
                    </div>
                  ))}
                  {identity?.user_id && (
                    <>
                      <div style={{ padding: '0.4rem 0.5rem', fontSize: '0.7rem', color: 'var(--tm-muted)', marginTop: '0.25rem', borderTop: '1px solid var(--tm-border)', paddingTop: '0.5rem', fontWeight: 600, letterSpacing: '0.04em', textTransform: 'uppercase' }}>{t('settings.account') ?? 'Account'}</div>
                      <div
                        onClick={() => { navigate('/learning'); setShowUserMenu(false) }}
                        style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: 'var(--tm-text-2)', display: 'flex', alignItems: 'center', gap: '0.4rem' }}
                        onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')}
                        onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}
                      >
                        <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }} />{t('nav.learning') ?? 'Обучение'}
                      </div>
                      <div
                        onClick={() => { setShowChannels(true); setShowUserMenu(false) }}
                        style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: 'var(--tm-text-2)', display: 'flex', alignItems: 'center', gap: '0.4rem' }}
                        onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')}
                        onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}
                      >
                        <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }} />{t('channels.menu') ?? 'Notification channels'}
                      </div>
                      <div
                        onClick={() => { setShowFacts(true); setShowUserMenu(false) }}
                        style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: 'var(--tm-text-2)', display: 'flex', alignItems: 'center', gap: '0.4rem' }}
                        onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')}
                        onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}
                      >
                        <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }} />{t('facts.menu') ?? 'Мои факты и предпочтения'}
                      </div>
                      <div
                        onClick={() => { setShowPasswordChange(true); setShowUserMenu(false) }}
                        style={{ padding: '0.3rem 0.5rem 0.3rem 1.2rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: 'var(--tm-text-2)', display: 'flex', alignItems: 'center', gap: '0.4rem' }}
                        onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')}
                        onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}
                      >
                        <span style={{ width: '0.75rem', textAlign: 'center', fontSize: '0.7rem' }} />{t('password.change') ?? 'Change password'}
                      </div>
                    </>
                  )}
                  <div
                    onClick={() => { loggedIn ? doLogout() : setShowLogin(true); setShowUserMenu(false) }}
                    style={{ padding: '0.4rem 0.5rem', cursor: 'pointer', fontSize: '0.8rem', borderRadius: '4px', color: 'var(--tm-danger)', marginTop: '0.5rem', borderTop: '1px solid var(--tm-border)', paddingTop: '0.5rem' }}
                    onMouseEnter={(e) => (e.currentTarget.style.background = 'rgba(255,255,255,0.05)')}
                    onMouseLeave={(e) => (e.currentTarget.style.background = 'transparent')}
                  >
                    {loggedIn ? t('action.logout') ?? 'Logout' : t('action.login') ?? 'Login'}
                  </div>
                </div>
              </HeaderPanel>
            )}
          </div>
        </HeaderGlobalBar>

        {/* Mobile nav dropdown */}
        {mobileNavOpen && (
          <div className="header-mobile-nav">
            {navItems.map(({ path, label }) => (
              <a
                key={path}
                href={path}
                className={`header-mobile-link ${activePage === path.slice(1) ? 'active' : ''}`}
                onClick={(e: React.MouseEvent) => { e.preventDefault(); navigate(path); setMobileNavOpen(false) }}
              >
                {t(label)}
                {path === '/agents' && pendingApprovals > 0 && (
                  <span className="nav-badge" style={{ background: '#e6b85c' }}>{pendingApprovals}</span>
                )}
                {path === '/artifacts' && artifactInboxCount > 0 && (
                  <span className="nav-badge" style={{ background: '#e6b85c' }}>{artifactInboxCount}</span>
                )}
              </a>
            ))}
            <div className="header-mobile-divider" />
            {CONFIG_GROUPS.map(({ title, items }) => {
              const visible = items.filter((i) => !i.adminOnly || identity?.role === 'admin')
              if (visible.length === 0) return null
              return (
                <div key={title}>
                  <div className="header-config-group-title">{t(title)}</div>
                  {visible.map(({ path, label }) => (
                    <a
                      key={path}
                      href={path}
                      className={`header-mobile-link ${activePage === path.slice(1) ? 'active' : ''}`}
                      onClick={(e: React.MouseEvent) => { e.preventDefault(); navigate(path); setMobileNavOpen(false) }}
                    >
                      {t(label)}
                    </a>
                  ))}
                </div>
              )
            })}
          </div>
        )}
      </Header>

      {/* Notification channels (self-service profile) */}
      {showChannels && identity?.user_id && (
        <ChannelsDialog userId={identity.user_id} onClose={() => setShowChannels(false)} />
      )}

      {/* Profile facts (self-service): edit what the agents know about you */}
      {showFacts && identity?.user_id && (
        <UserFactsDialog userId={identity.user_id} onClose={() => setShowFacts(false)} />
      )}

      {/* Change own password (self-service) */}
      {showPasswordChange && identity?.user_id && (
        <PasswordChangeDialog onClose={() => setShowPasswordChange(false)} />
      )}

      {/* Login modal */}
      {showLogin && (
        <AppModal onClose={() => setShowLogin(false)} panelStyle={{ width: '420px' }}>
            <Heading style={{ fontSize: '1.1rem', marginBottom: '0.75rem' }}>{t('action.login') ?? 'Sign in'}</Heading>
            <p style={{ marginBottom: '1rem', color: 'var(--tm-text-2)' }}>
              {t('login.description') ?? 'Sign in to the Temporality workspace.'}
            </p>
            <LoginFields
              mode={loginMode}
              onModeChange={setLoginMode}
              loginName={loginName}
              onLoginNameChange={setLoginName}
              loginPassword={loginPassword}
              onLoginPasswordChange={setLoginPassword}
              token={token}
              onTokenChange={setToken}
              busy={loginBusy}
              error={loginError}
              onSubmitPassword={doPasswordLogin}
              onSubmitToken={doLogin}
            />
            <div className="form-actions" style={{ marginTop: '0.75rem' }}>
              <Button kind="secondary" onClick={() => setShowLogin(false)}>{t('action.cancel') ?? 'Cancel'}</Button>
            </div>
        </AppModal>
      )}

      {/* Project edit/create modal */}
      {(!!editProject || showNewProject) && (
        <AppModal onClose={() => { setEditProject(null); setShowNewProject(false); setNewProjectName(''); setNewProjectID(''); setNewProjectIDTouched(false); setNewProjectDesc(''); setProjectMembers([]); setMemberDraft([]); setNewMemberUser('') }} panelStyle={{ width: '560px', maxWidth: '95vw', maxHeight: '90vh', overflowY: 'auto' }}>
            <Heading style={{ fontSize: '1.1rem', marginBottom: '0.75rem' }}>{editProject ? (t('action.edit') ?? 'Edit') + ' ' + (t('nav.projects') ?? 'project') : (t('new.project') ?? 'New project')}</Heading>
            {!editProject && (
              <TextInput
                id="project-id"
                labelText={t('projects.id') ?? 'Project ID'}
                value={newProjectID}
                onChange={(e: React.ChangeEvent<HTMLInputElement>) => { setNewProjectID(e.target.value); setNewProjectIDTouched(true) }}
                placeholder="my-project"
              />
            )}
            <TextInput
              id="project-name"
              labelText={t('projects.name') ?? 'Name'}
              value={editProject?.name ?? newProjectName}
              onChange={(e: React.ChangeEvent<HTMLInputElement>) => {
                if (editProject) setEditProject({ ...editProject, name: e.target.value })
                else {
                  setNewProjectName(e.target.value)
                  // Auto-suggest the id slug until the user edits it by hand:
                  // «Research & Development» → research-development.
                  if (!newProjectIDTouched) {
                    setNewProjectID(e.target.value.trim().toLowerCase().replace(/\s+/g, '-').replace(/[^a-z0-9-]/g, ''))
                  }
                }
              }}
              placeholder="My Project"
            />
            <TextInput
              id="project-desc"
              labelText={t('projects.description') ?? 'Description'}
              value={editProject?.description ?? newProjectDesc}
              onChange={(e: React.ChangeEvent<HTMLInputElement>) => {
                if (editProject) setEditProject({ ...editProject, description: e.target.value })
                else setNewProjectDesc(e.target.value)
              }}
              placeholder={t('projects.description_placeholder') ?? 'What this project is about'}
            />
            {orgFlat.length > 0 && (
              <fieldset style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.75rem', marginTop: '0.5rem' }}>
                <legend style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)', padding: '0 0.25rem' }}>{t('projects.org_units') ?? 'Organizational areas'}</legend>
                <p style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', margin: '0 0 0.5rem' }}>
                  {t('projects.org_units_hint') ?? 'The project is visible to users of these units and their sub-units.'}
                </p>
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.35rem', maxHeight: '180px', overflowY: 'auto' }}>
                  {orgFlat.map(({ unit, depth }) => {
                    const checked = editProject ? (editProject.org_units ?? []).includes(unit.id) : newProjectOrgUnits.includes(unit.id)
                    const toggle = (on: boolean) => {
                      if (editProject) {
                        const current = editProject.org_units ?? []
                        setEditProject({ ...editProject, org_units: on ? [...current, unit.id] : current.filter((x: string) => x !== unit.id) })
                      } else {
                        setNewProjectOrgUnits((prev) => on ? [...prev, unit.id] : prev.filter((x: string) => x !== unit.id))
                      }
                    }
                    return (
                      <label key={unit.id} style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', cursor: 'pointer', fontSize: '0.8rem', paddingLeft: `${depth}rem` }}>
                        <input type="checkbox" checked={checked} onChange={(e) => toggle(e.target.checked)} />
                        {unit.name}
                      </label>
                    )
                  })}
                </div>
              </fieldset>
            )}
            {editProject && (
              <>
                <Select
                  id="project-agent"
                  labelText={t('projects.default_agent') ?? 'Default agent'}
                  value={editProject.default_agent_id ?? ''}
                  onChange={(e: React.ChangeEvent<HTMLSelectElement>) => setEditProject({ ...editProject, default_agent_id: e.target.value })}
                >
                  <SelectItem value="" text={t('projects.none_user_chooses') ?? 'None (user chooses)'} />
                  {allAgents.map((a) => <SelectItem key={a.id} value={a.id} text={a.name} />)}
                </Select>
                <TextInput
                  id="project-model"
                  labelText={t('projects.default_model') ?? 'Default model (override)'}
                  value={editProject.default_model ?? ''}
                  onChange={(e: React.ChangeEvent<HTMLInputElement>) => setEditProject({ ...editProject, default_model: e.target.value })}
                  placeholder={t('projects.default_model_placeholder') ?? 'Leave empty to use agent\'s model'}
                />
                <Toggle
                  id="project-intake"
                  labelText={t('projects.intake_label') ?? 'Accept channel-initiated tasks'}
                  toggled={!!editProject.intake_enabled}
                  onToggle={(checked: boolean) => setEditProject({ ...editProject, intake_enabled: checked })}
                />
                <p style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', margin: '-0.25rem 0 0' }}>
                  {t('projects.intake_helper') ?? 'When off, start_task refuses to route channel messages to this project (docs/inbound-messages.md §12).'}
                </p>
                <fieldset style={{ border: '1px solid var(--tm-border)', borderRadius: '6px', padding: '0.75rem', marginTop: '0.5rem' }}>
                  <legend style={{ fontSize: '0.75rem', color: 'var(--tm-text-2)', padding: '0 0.25rem' }}>{t('projects.members') ?? 'Members'}</legend>
                  <p style={{ fontSize: '0.7rem', color: 'var(--tm-text-3)', margin: '0 0 0.5rem' }}>
                    {t('projects.members_hint') ?? 'Explicit members see the project even outside its org units.'}
                  </p>
                  <div style={{ display: 'flex', flexDirection: 'column', gap: '0.5rem' }}>
                    {memberDraft.length === 0 && (
                      <p style={{ fontSize: '0.8rem', color: 'var(--tm-text-3)', margin: 0 }}>
                        {t('projects.members_none') ?? 'No explicit members — access comes from org units.'}
                      </p>
                    )}
                    {memberDraft.map((m) => {
                      const user = allUsers.find((u) => u.id === m.user_id)
                      return (
                        <div key={m.user_id} style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', minWidth: 0 }}>
                          <span style={{ flex: 1, minWidth: 0, fontSize: '0.875rem', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{user ? user.name : m.user_id}</span>
                          <select
                            aria-label={t('projects.member_role') ?? 'Role'}
                            value={m.role}
                            onChange={(e) => setMemberDraft(memberDraft.map((x) => x.user_id === m.user_id ? { ...x, role: e.target.value } : x))}
                            style={{ background: 'var(--tm-bg)', color: 'var(--tm-text)', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.25rem 0.5rem', fontSize: '0.8rem', flexShrink: 0, maxWidth: '9rem' }}
                          >
                            <option value="viewer">{t('projects.role_viewer') ?? 'Viewer'}</option>
                            <option value="writer">{t('projects.role_writer') ?? 'Writer'}</option>
                            <option value="operator">{t('projects.role_operator') ?? 'Operator'}</option>
                            <option value="admin">{t('projects.role_admin') ?? 'Admin'}</option>
                          </select>
                          <Button size="sm" kind="danger--ghost" hasIconOnly renderIcon={TrashCan} iconDescription={t('action.delete') ?? 'Delete'} onClick={() => setMemberDraft(memberDraft.filter((x) => x.user_id !== m.user_id))} />
                        </div>
                      )
                    })}
	                    <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', marginTop: '0.25rem' }}>
	                      {/* The user picker is a searchable combobox, not a native
			                  select: directories run to hundreds of people, and
			                  scrolling a bare list for one name is the same UX trap
			                  the saga/agent pickers already fixed. Already-added
			                  members drop out of the suggestions. */}
		                  <div style={{ flex: 1, minWidth: 0 }}>
		                    <FloatingComboBox
		                      id="project-member-user"
		                      size="sm"
		                      items={allUsers
		                        .filter((u) => !memberDraft.some((m) => m.user_id === u.id))
		                        .map((u) => ({ id: u.id, text: u.name }))}
		                      itemToString={(item) => (item ? item.text : '')}
		                      selectedItem={allUsers.filter((u) => u.id === newMemberUser).map((u) => ({ id: u.id, text: u.name }))[0] ?? null}
		                      onChange={({ selectedItem }) => setNewMemberUser((selectedItem as { id: string } | null)?.id ?? '')}
		                      placeholder={allUsers.length === 0 ? (t('projects.members_no_users') ?? 'No users') : (t('projects.members_pick_user') ?? 'Pick a user…')}
		                      titleText={t('projects.members_user') ?? 'User'}
		                    />
		                  </div>
                      <select
                        aria-label={t('projects.member_role') ?? 'Role'}
                        value={newMemberRole}
                        onChange={(e) => setNewMemberRole(e.target.value)}
                        style={{ background: 'var(--tm-bg)', color: 'var(--tm-text)', border: '1px solid var(--tm-border)', borderRadius: '4px', padding: '0.25rem 0.5rem', fontSize: '0.8rem' }}
                      >
                        <option value="viewer">{t('projects.role_viewer') ?? 'Viewer'}</option>
                        <option value="writer">{t('projects.role_writer') ?? 'Writer'}</option>
                        <option value="operator">{t('projects.role_operator') ?? 'Operator'}</option>
                        <option value="admin">{t('projects.role_admin') ?? 'Admin'}</option>
                      </select>
                      <Button size="sm" kind="ghost" disabled={!newMemberUser} onClick={() => { setMemberDraft([...memberDraft, { user_id: newMemberUser, role: newMemberRole }]); setNewMemberUser('') }}>
                        {t('action.add') ?? 'Add'}
                      </Button>
                    </div>
                  </div>
                </fieldset>
              </>
            )}
            {projectFormError && (
              <div role="alert" style={{ color: '#ffb4ab', fontSize: '0.78rem', margin: '0.5rem 0' }}>{projectFormError}</div>
            )}
            <div className="form-actions">
              <Button kind="secondary" disabled={savingProject} onClick={() => { setEditProject(null); setShowNewProject(false); setNewProjectName(''); setNewProjectID(''); setNewProjectIDTouched(false); setNewProjectDesc(''); setProjectMembers([]); setMemberDraft([]); setNewMemberUser(''); setProjectFormError('') }}>{t('action.cancel') ?? 'Cancel'}</Button>
              <Button onClick={() => void saveProject()} disabled={savingProject || (!editProject && !newProjectID.trim())}>{savingProject ? (t('common.saving') ?? 'Saving…') : (editProject ? (t('action.save') ?? 'Save') : (t('action.create') ?? 'Create'))}</Button>
            </div>
        </AppModal>
      )}

      {confirmDelete && (
        <AppModal onClose={() => setConfirmDelete(null)} panelStyle={{ width: '460px' }}>
            <Heading>{t('projects.delete_confirm')}</Heading>
            <p style={{ color: 'var(--tm-text-3)', margin: '0.75rem 0' }}>
              {t('projects.delete_warning', { name: projects.find((p) => p.id === confirmDelete)?.name ?? confirmDelete })}
            </p>
            <div className="form-actions">
              <Button kind="secondary" onClick={() => setConfirmDelete(null)}>{t('action.cancel')}</Button>
              <Button kind="danger" onClick={() => { const id = confirmDelete; setConfirmDelete(null); void deleteProject(id) }}>{t('action.delete')}</Button>
            </div>
        </AppModal>
      )}

      {!loggedIn ? (
        identity === null && !authRequired ? (
          // Booting on a possibly-tokenless install: whoami decides whether the
          // login screen or the anonymous admin onboarding applies.
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', minHeight: 'calc(100vh - 3rem)' }}>
            <img src="/temporality.svg" alt="Temporality" style={{ height: '48px', opacity: 0.6 }} />
          </div>
        ) : (
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', minHeight: 'calc(100vh - 3rem)', padding: '1rem' }}>
          <div style={{ maxWidth: '380px', width: '100%', textAlign: 'center' }}>
            <img src="/temporality.svg" alt="Temporality" style={{ height: '48px', marginBottom: '1rem' }} />
            <h1 style={{ fontSize: '1.25rem', fontWeight: 500, marginBottom: '0.5rem', color: 'var(--tm-text)' }}>Temporality</h1>
            <p style={{ color: 'var(--tm-text-2)', fontSize: '0.875rem', marginBottom: '1.5rem' }}>{t('login.description') ?? 'Sign in to the Temporality workspace.'}</p>
            {authRequired && (
              <p style={{ color: 'var(--tm-text-3)', fontSize: '0.72rem', marginBottom: '1rem', lineHeight: 1.5 }}>
                {t('login.auth_required_hint') ?? 'Authentication is enabled on this installation (KERNEL_AUTH_TOKENS or an existing user). Sign in with a workspace user, an API token, or one of the KERNEL_AUTH_TOKENS entries from your .env.'}
              </p>
            )}
            {sso?.sso.enabled && (
              <>
                <Button
                  kind="primary"
                  onClick={() => { window.location.href = `${KERNEL_API}/v1/auth/oidc/start` }}
                  style={{ width: '100%', marginBottom: '0.75rem' }}
                >
                  {t('login.sso_button', { name: sso.sso.display_name || 'SSO' })}
                </Button>
                {/* Local credentials stay below the SSO button: admins keep the
                  break-glass path (docs/auth-federation.md §5.5) and tokenless
                  service flows keep the API-token mode. */}
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', margin: '0.75rem 0', color: 'var(--tm-text-3)', fontSize: '0.75rem' }}>
                  <span style={{ flex: 1, height: '1px', background: 'var(--tm-border)' }} />
                  {t('login.sso_or') ?? 'or'}
                  <span style={{ flex: 1, height: '1px', background: 'var(--tm-border)' }} />
                </div>
              </>
            )}
            <LoginFields
              mode={loginMode}
              onModeChange={setLoginMode}
              loginName={loginName}
              onLoginNameChange={setLoginName}
              loginPassword={loginPassword}
              onLoginPasswordChange={setLoginPassword}
              token={token}
              onTokenChange={setToken}
              busy={loginBusy}
              error={loginError}
              fullWidth
              onSubmitPassword={doPasswordLogin}
              onSubmitToken={doLogin}
            />
          </div>
        </div>
        )
      ) : (
        <>
          {/* The wizard may have logged in as the freshly created admin (the
            token is already in localStorage) — refresh identity along with
            projects so role-dependent UI matches the new caller. */}
          {onboarding && <Onboarding onComplete={() => {
            void whoami().then(setIdentity).catch(() => {})
            // The wizard just created the first project: land in it instead of
            // the global filter — the workspace/chat pages it opens next need
            // a concrete project (docs/activity-scoping.md §7).
            void loadProjects().then((list) => {
              const real = list?.find((p) => p.id !== INTAKE_PROJECT_ID)
              if (real) selectProject(real.id)
            })
          }} />}
          <Content id="main-content">
            {children({ project, setProject: selectProject, projectDefaultAgent: projects.find((p) => p.id === project)?.default_agent_id, projectDefaultModel: projects.find((p) => p.id === project)?.default_model, refreshProjects: () => { void loadProjects() } })}
          </Content>
        </>
      )}
    </Theme>
  )
}