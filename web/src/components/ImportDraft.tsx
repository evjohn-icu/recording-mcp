import { createContext, useContext, useState, type ReactNode, type Dispatch, type SetStateAction } from 'react'

type ImportDraft = [File | null, Dispatch<SetStateAction<File | null>>]
const ImportDraftContext = createContext<ImportDraft | null>(null)

// Mounted inside AuthGate: route changes retain the File, logout releases it.
export function ImportDraftProvider({ children }: { children: ReactNode }) {
  const draft = useState<File | null>(null)
  return <ImportDraftContext value={draft}>{children}</ImportDraftContext>
}

export function useImportDraft(): ImportDraft {
  const draft = useContext(ImportDraftContext)
  if (!draft) throw new Error('导入草稿需要登录会话')
  return draft
}
