export function sourceStateLabel(value: string): string {
  switch (value) {
    case 'current': return '来源当前有效'
    case 'superseded': return '来源已被修订'
    case 'unavailable': return '来源不可用'
    default: return '状态未知'
  }
}

export function assertionStateLabel(value: string): string {
  switch (value) {
    case 'proposed': return '待核对建议'
    case 'unverified': return '尚未核实'
    case 'explicitly_confirmed': return '已明确确认'
    default: return '状态未知'
  }
}
