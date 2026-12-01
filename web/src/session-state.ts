let generation = 0
const resetListeners = new Set<() => void>()
const expiredListeners = new Set<() => void>()

export function sessionGeneration(): number { return generation }

export function resetSession(): void {
  generation += 1
  for (const listener of resetListeners) listener()
}

export function onSessionReset(listener: () => void): () => void {
  resetListeners.add(listener)
  return () => { resetListeners.delete(listener) }
}

export function onSessionExpired(listener: () => void): () => void {
  expiredListeners.add(listener)
  return () => { expiredListeners.delete(listener) }
}

export function notifySessionExpired(): void {
  for (const listener of expiredListeners) listener()
}
