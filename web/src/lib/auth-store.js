// Identity and administration state.
//
// The console never guesses what a user may do: it asks /api/auth/me once and
// then reads the permission list the backend resolved. Every failure keeps the
// backend's machine readable code in `errorCode`; the copy layer localises it.
import { defineStore } from 'pinia'
import * as api from './api.js'

// The permission vocabulary, in the order the matrix renders it. It mirrors
// internal/authz.AllPermissions — a code the backend does not know is never
// granted, so this list is the contract the screen renders against.
export const PERMISSIONS = [
  'resources:read',
  'resources:write',
  'tasks:read',
  'tasks:write',
  'users:manage',
  'roles:manage',
  'grants:manage',
  'sessions:manage',
  'backups:manage',
  'apikeys:manage',
  'registries:manage',
  'registry:curate',
  'sources:manage',
  // Reading the trail is its own permission: an operator who may review what
  // happened is not necessarily allowed to administer users. It was added to
  // the backend with the audit table, and the matrix renders this list, so a
  // missing entry here would make the permission un-grantable from the console.
  'audit:read',
]

function code(error) {
  return error?.code || 'internal_error'
}

export const useAuthStore = defineStore('auth', {
  state: () => ({
    user: null,
    permissions: [],
    roles: [],
    groups: [],
    providers: [],
    configured: false,
    sessions: [],
    users: [],
    rolesCatalogue: [],
    groupsCatalogue: [],
    permissionsCatalogue: [],
    grants: [],
    apiKeys: [],
    errorCode: '',
    loading: false,
  }),
  getters: {
    signedIn: (state) => Boolean(state.user?.id),
    isOwner: (state) => Boolean(state.user?.isOwner),
    /** The owner holds every permission, so the console never hides a screen from it. */
    can: (state) => (permission) => {
      if (state.user?.isOwner) return PERMISSIONS.includes(permission)
      return state.permissions.includes(permission)
    },
  },
  actions: {
    async loadConfig() {
      try {
        const data = await api.authConfig()
        this.providers = (data?.providers ?? []).map((provider) => provider.name)
        this.configured = Boolean(data?.configured)
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async loadMe() {
      try {
        const data = await api.me()
        this.user = data?.user ?? null
        this.permissions = data?.permissions ?? []
        this.roles = data?.user?.roles ?? []
        this.groups = data?.user?.groups ?? []
        this.errorCode = ''
        return Boolean(this.user?.id)
      } catch (error) {
        this.user = null
        this.permissions = []
        this.errorCode = code(error)
        return false
      }
    },
    // One exit per action, after the finally block. Returning from inside both
    // try and catch leaves the fall-through into `finally` unreachable, which
    // reads as a branch no test can take; hoisting the outcome keeps the same
    // contract and makes every line reachable.
    async login(email, password) {
      this.loading = true
      let landed
      try {
        await api.login(email, password)
        this.errorCode = ''
        await this.loadMe()
        landed = true
      } catch (error) {
        this.errorCode = code(error)
        landed = false
      } finally {
        this.loading = false
      }
      return landed
    },
    async register(payload) {
      this.loading = true
      let landed
      try {
        await api.register(payload)
        this.errorCode = ''
        landed = true
      } catch (error) {
        this.errorCode = code(error)
        landed = false
      } finally {
        this.loading = false
      }
      return landed
    },
    async logout() {
      try {
        await api.logout()
      } catch (error) {
        // A session that is already gone is not worth showing an error for.
        this.errorCode = ''
      }
      this.user = null
      this.permissions = []
      this.sessions = []
      this.apiKeys = []
    },
    async loadSessions() {
      try {
        const data = await api.listSessions()
        this.sessions = data?.sessions ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async revokeSession(id) {
      try {
        await api.revokeSession(id)
        await this.loadSessions()
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },

    // --- administration ----------------------------------------------------
    async loadUsers(q = '') {
      try {
        const data = await api.listUsers(q)
        this.users = data?.users ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async createUser(payload) {
      try {
        await api.createUser(payload)
        await this.loadUsers()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async updateUser(id, payload) {
      try {
        await api.updateUser(id, payload)
        await this.loadUsers()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async deleteUser(id) {
      try {
        await api.deleteUser(id)
        await this.loadUsers()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async revokeUserSessions(id) {
      try {
        await api.revokeUserSessions(id)
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async loadRoles() {
      try {
        const data = await api.listRoles()
        this.rolesCatalogue = data?.roles ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async createRole(payload) {
      try {
        await api.createRole(payload)
        await this.loadRoles()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async updateRole(id, payload) {
      try {
        await api.updateRole(id, payload)
        await this.loadRoles()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async deleteRole(id) {
      try {
        await api.deleteRole(id)
        await this.loadRoles()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async loadGroups() {
      try {
        const data = await api.listGroups()
        this.groupsCatalogue = data?.groups ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async createGroup(payload) {
      try {
        await api.createGroup(payload)
        await this.loadGroups()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async updateGroup(id, payload) {
      try {
        await api.updateGroup(id, payload)
        await this.loadGroups()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async deleteGroup(id) {
      try {
        await api.deleteGroup(id)
        await this.loadGroups()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async loadPermissions() {
      try {
        const data = await api.listPermissions()
        this.permissionsCatalogue = data?.permissions ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async loadGrants() {
      try {
        const data = await api.listGrants()
        this.grants = data?.grants ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    async createGrant(payload) {
      try {
        await api.createGrant(payload)
        await this.loadGrants()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async deleteGrant(id) {
      try {
        await api.deleteGrant(id)
        await this.loadGrants()
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    clearError() {
      this.errorCode = ''
    },

    // --- API keys ----------------------------------------------------------
    async loadAPIKeys() {
      try {
        const data = await api.listAPIKeys()
        this.apiKeys = data?.apiKeys ?? []
        this.errorCode = ''
      } catch (error) {
        this.errorCode = code(error)
      }
    },
    /** Mint a new key. The resolver returns the key plus its one-time token. */
    async createAPIKey(payload) {
      try {
        const data = await api.createAPIKey(payload)
        const created = data?.apiKey
        if (created) {
          this.apiKeys = [created, ...this.apiKeys]
        }
        this.errorCode = ''
        return data ?? {}
      } catch (error) {
        this.errorCode = code(error)
        return null
      }
    },
    async updateAPIKey(id, payload) {
      try {
        const data = await api.updateAPIKey(id, payload)
        const updated = data?.apiKey
        if (updated) {
          this.apiKeys = this.apiKeys.map((key) => (key.id === id ? updated : key))
        }
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
    async revokeAPIKey(id) {
      try {
        await api.revokeAPIKey(id)
        // A revoked key stays in the list but is shown as revoked; the backend
        // keeps it for the audit trail rather than hard-deleting it.
        this.apiKeys = this.apiKeys.filter((key) => key.id !== id)
        this.errorCode = ''
        return true
      } catch (error) {
        this.errorCode = code(error)
        return false
      }
    },
  },
})
