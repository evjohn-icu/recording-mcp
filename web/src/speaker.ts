export function speakerLabel(label?: string | null): string {
  if (!label) return '说话人未知'
  const diarization = /^diar:[^:]+:SPEAKER_(\d{1,6})$/.exec(label)
  return diarization ? `说话人 ${Number(diarization[1]) + 1}` : label
}
