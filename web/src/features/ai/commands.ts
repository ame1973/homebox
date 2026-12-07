import { z } from 'zod'
import { type WriteContext } from '@/lib/api/client'
import { input, pathIDSchema, text } from '@/lib/api/domain'
import { checkedReviewDecision, submitReviewDecision, type Review, type ReviewDecision } from '@/lib/api/reviews'
import { freezeReviewedCommand } from '@/lib/reviewed-command'
import { reviewedReviewContext, type ReviewContext } from './model'

export type ReviewCommandInput = Readonly<{ source: ReviewContext; decision: ReviewDecision }>
export type ReviewCommand = ReviewCommandInput & Readonly<{ key: string }>
const proposalSchema = z.strictObject({ source: z.unknown(), decision: z.unknown() })

function checkedProposal(value: unknown): ReviewCommandInput {
  const proposal = input(proposalSchema, value)
  const source = reviewedReviewContext(proposal.source)
  input(pathIDSchema, source.review.id)
  const decision = checkedReviewDecision(source.review, proposal.decision, source.item.revision)
  return { source, decision }
}

export function freezeReviewCommand(proposal: ReviewCommandInput): ReviewCommand {
  return freezeReviewedCommand(checkedProposal(proposal))
}

// Reconcile only the exact reviewed source, body and key; never reread, rebase or retry.
export async function sendReviewCommand(command: ReviewCommand, csrfToken: string, signal: AbortSignal): Promise<Review> {
  const { key, ...proposal } = command, checked = checkedProposal(proposal)
  const context: WriteContext = { csrfToken, signal, idempotencyKey: input(text(8, 128), key) }
  return submitReviewDecision(checked.decision, { ...context, review: checked.source.review, item: checked.source.item })
}

export function reviewCommandReadRoots(command: ReviewCommand): readonly (readonly string[])[] {
  const roots = [['reviews'], ['catalog'], ['holdings'], ['purchases'], ['assets'], ['media'], ['system', 'sync-status']]
  if (command.source.review.field_key === 'category' && command.decision.action !== 'reject') roots.push(['taxonomy', 'categories'])
  if (command.source.review.field_key === 'tag' && command.decision.action !== 'reject') roots.push(['taxonomy', 'tags'])
  return roots
}
