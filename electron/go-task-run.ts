/**
 * go-bridge(task run): the Node side of a Task subagent run the Go server
 * drives itself (server-go/internal/turns/task_run.go). Go runs the loop,
 * writes the record's status and result, the crew rows, the tool-progress
 * log lines and the result and error texts; what lives in Node's contexts
 * stays here, as executeAgent has it:
 *
 * - `run-setup` (/__alma_go/turn/task, in the turn's tool context):
 *   executeAgent's reads for the built-in lanes (a coder without a model
 *   too, when its coding agent resolves to the built-in one) — the current
 *   model, the preferred one, the subagent's tools, prompt, options and contexts — as
 *   the SubagentRequest Go runs. Nothing is written yet, so a `fallback`
 *   still hands the run to executeAgent ("run"). The async context the run's
 *   ops need (the subagent's tool hooks context) is kept with the run.
 * - /__alma_go/turn/task-run (goTaskRunOp), in that context, also after the
 *   turn ended (a background run):
 *   - `record`: fields into taskManager's map; `start` opens the run (the
 *     rearview line, the trace, the notes setup deferred, a background run's
 *     running flag); `result` closes it (the completion listeners, the
 *     rearview end).
 *   - `call`: answerGoSubagentCall.
 *   - `event`: the progress events, tracing, a tool log line Go wrote.
 *   - `finish`: tracing, usage, the plugin hook and the final progress event;
 *     a failure's log line, answering the stack of the error executeAgent
 *     would have thrown.
 */
import { AsyncLocalStorage } from 'node:async_hooks';
import type { UIMessage } from 'ai';
import {
    buildSubagentEnvironmentNote,
    fireSubagentDidCompleteHook,
    getSystemPromptForSubagent,
    getToolsForSubagent,
    resolveCoderExecutionStrategy,
    resolveExplicitACPModel,
    resolvePreferredBuiltinModel,
    resolveSubagentServiceTierHeader,
    SUBAGENT_TOOL_SETS,
    trackGoAgentRun,
} from './tools/agentExecutor';
import { adoptTaskFields, appendTaskMessage, getTask, notifyTaskCompletion, type TaskRecord, type TaskResult } from './tools/taskManager';
import { clearSubagentActivity, touchSubagentActivity } from './tools/subagentControl';
import { syncTaskResultToCrew } from './tools/agentCrewService';
import { getCurrentModelContext, resolveCurrentModel } from './tools/modelRegistry';
import { createSubagentContext, labelSubagentContext, type SubagentStreamContext } from './tools/subagentStreaming';
import { getSubagentExecutionInfo } from './tools/subagentContext';
import { toolHooksContext, visitRearviewForTools, type ToolExecutionContext } from './tools/toolHooks';
import { cleanToolResult } from './tools/toolResultCleaner';
import { bashApprovalGate } from './tools/bash';
import { getBashStreamingInfo } from './tools/bashStreamingContext';
import { rearview } from './rearview';
import { skillsManager } from './skills/skillsManager';
import { databaseService } from './database-sqlite';
import { agentTracingService } from './services/agentTracingService';
import { getManagedAgentCatalogPrompt, getManagedAgentSystemPrompt, getManagedAgentsSettings, resolveSubagentMaxSteps } from './tools/managedAgents';
import { parseModelString } from './model-utils';
import { getAIModelByProviderId, getStatelessResponsesProviderOptions } from './ai-model';
import { recordAuxUsage } from './usage-tracking';
import { getReasoningProviderOptions, mergeProviderOptions } from './reasoning-provider-options';
import type { JSONObject } from '@ai-sdk/provider';
import { resolveModelCapabilities, resolveModelCapabilitiesFromString } from './resolve-model-capabilities';
import { contextLimitKey, effectiveContextWindow } from './contextLimits';
import { estimateTokensFromText } from './token-counter';
import { resolveCompactionSettings } from './compaction-settings';
import { createSubagentCompactionStep } from './tools/subagentCompaction';
import { resolveSubagentVisionInput } from './tools/subagentVision';
import {
    answerGoSubagentCall,
    cancelGoSubagentRun,
    goSubagentError,
    goSubagentNativeTools,
    goSubagentsEnabled,
    resolveGoSubagentProvider,
    goSubagentModelFlags,
    goSubagentPreferredBlocker,
    goSubagentSession,
    type GoSubagentEnd,
    type GoSubagentHandlers,
    type GoSubagentRequest,
} from './go-subagent-bridge';
import { toolSchemas, toWire } from './go-turn-bridge';
import { subagentSessionId, withSessionHeader } from './llm-session';
import { builtinToolKey, builtInToolsInGo } from './turn-tools';
import { providerRegistry } from './plugins/providerRegistry';
import type { UIPart } from './streaming-delta-types';

type Body = Record<string, unknown>;


type RunState = {
    task: TaskRecord;
    threadId?: string;
    /** Runs a function in the async context run-setup left (the subagent's tool hooks context). */
    inContext: <R>(fn: () => R) => R;
    handlers: GoSubagentHandlers;
    progress: { context: SubagentStreamContext; onStreamProgress: NonNullable<ReturnType<typeof getSubagentExecutionInfo>>['onStreamProgress'] } | null;
    abortSignal?: AbortSignal;
    onAbort?: () => void;
    traceMsgId: string;
    traceThreadId: string;
    execModelId: string | null;
    execProvider: string | null;
    executionModelString: string;
    notes: string[];
    lastMessage: UIMessage | null;
    started: boolean;
    /** go-bridge(task-finish): Go traces the run, writes its usage row and makes the failure's stack (its record start says so). */
    goFinish: boolean;
    /** A stream_error came: with progress, what executeAgent catches is readUIMessageStream's plain Error. */
    streamErrored: boolean;
    settle?: (result: { success: boolean; result: string; error?: string }) => void;
};

/** go-bridge(task-finish) (G3b) and G3c's pushes and compact gate; ALMA_NODE_GEN_TASK_RUNTIME=1 (or _OWNER / _REGISTRY) keeps them in Node. */
const goTaskFinishOn = (): boolean =>
    process.env.ALMA_NODE_GEN_TASK_RUNTIME !== '1' && process.env.ALMA_NODE_GEN_OWNER !== '1' && process.env.ALMA_NODE_GEN_REGISTRY !== '1';

const runs = new Map<string, RunState>();

const str = (v: unknown): string | undefined => (typeof v === 'string' && v !== '' ? v : undefined);

/**
 * run-setup: the SubagentRequest of a run Go drives, or why it cannot. The
 * record (body.fields) is read, not adopted: `record` with `start` puts it
 * into the map, and a fallback's `run` does.
 */
export async function goTaskRunSetup(body: Body): Promise<Body> {
    const taskId = str(body.taskId);
    if (!taskId || !Array.isArray(body.fields)) return { error: 'taskId and fields are required' };
    const task = { ...(getTask(taskId) ?? {}), ...Object.fromEntries(fieldPairs(body)) } as TaskRecord;
    const info = getSubagentExecutionInfo();
    const threadId = info?.threadId;
    const parentMessageId = info?.parentMessageId;
    const parentToolCallId = str(body.toolCallId);
    const onStreamProgress = info?.onStreamProgress;
    const abortSignal = info?.abortSignal;
    // executeAgentWithCurrentModel's check: Go writes the result.
    const model = await resolveCurrentModel(threadId);
    if (!model) return { noModel: true };
    if (!goSubagentsEnabled()) return { fallback: true };
    // executeAgent's coder without a model: the configured coding agent. Go
    // runs the built-in strategy (its fallback warning the first note);
    // Claude Code and an ACP provider stay executeAgent's.
    const notes: string[] = [];
    // A preferred model on an ACP provider runs as that agent: executeAgent's.
    if (resolveExplicitACPModel(task)) return { fallback: true };
    if (task.subagentType === 'coder' && !task.model?.trim()) {
        const strategy = await resolveCoderExecutionStrategy(task);
        if (strategy.kind !== 'builtin') return { fallback: true };
        if (strategy.warning) notes.push(`⚠️ ${strategy.warning}`);
    }

    const savedContext = toolHooksContext.getContext();
    const context = threadId && parentMessageId && onStreamProgress ? createSubagentContext(task.id, threadId, parentMessageId, parentToolCallId) : null;
    // G3c step 3: a pushed setup carries the subagent message id Go put in its request.
    const goMessageId = str(body.subagentMessageId);
    if (context && goMessageId) context.subagentMessageId = goMessageId;

    const tools = getToolsForSubagent(task.subagentType);
    let systemPrompt = getSystemPromptForSubagent(task.subagentType) + buildSubagentEnvironmentNote(task);
    const managedAgentPrompt = getManagedAgentSystemPrompt(task.agentProfileId);
    if (managedAgentPrompt) {
        systemPrompt += `\n\n<managed_agent_profile>\n${managedAgentPrompt}\n</managed_agent_profile>`;
        systemPrompt +=
            '\n\nWhen delegating to another managed specialist, call the Task tool with agent_id instead of only relying on a generic subagent_type.';
    }
    const managedAgentCatalogPrompt = getManagedAgentCatalogPrompt(task.agentProfileId);
    if (managedAgentCatalogPrompt) {
        systemPrompt += `\n\n<managed_agent_catalog>\n${managedAgentCatalogPrompt}\n</managed_agent_catalog>`;
    }
    const skillsSplit = skillsManager.subagentSplit();
    const toolKeys = SUBAGENT_TOOL_SETS[task.subagentType] || [];
    if (toolKeys.includes('Skill')) {
        if (skillsSplit.enabled.length > 0) {
            const skillsContext = skillsManager.buildSkillsContext(skillsSplit.enabled);
            if (skillsContext) {
                systemPrompt += `\n\n<available_skills>\n${skillsContext}\n</available_skills>`;
                systemPrompt += `\n\nWhen you need extended capabilities (web search, web fetch, etc.), use the Skill tool to invoke the appropriate skill from <available_skills>. Follow skill instructions exactly.`;
            }
        }
    }

    const preferredModel = await resolvePreferredBuiltinModel(task, content => notes.push(content));
    const executionModel = preferredModel || model;
    const parentModelContext = getCurrentModelContext(threadId ?? task.parentThreadId ?? undefined);
    const executionModelString = preferredModel
        ? (task.model?.trim() ?? null)
        : parentModelContext && parentModelContext.model === model
          ? `${parentModelContext.providerId}:${parentModelContext.modelId}`
          : null;
    // executeAgent's conditions for a Go loop; anything else is its own streamText.
    if (!executionModelString) return { fallback: true };
    const parsedExec = parseModelString(executionModelString);
    if (!parsedExec) return { fallback: true };
    const resolved = resolveGoSubagentProvider(parsedExec.providerId);
    if ('blocker' in resolved) {
        console.info(`[Subagent ${task.id}] runs in Node: ${resolved.blocker}`);
        return { fallback: true };
    }
    const preferredBlocker = goSubagentPreferredBlocker(resolved.providerType, preferredModel !== null);
    if (preferredBlocker) {
        console.info(`[Subagent ${task.id}] runs in Node: ${preferredBlocker}`);
        return { fallback: true };
    }
    if ((await resolveModelCapabilities(parsedExec.providerId, parsedExec.modelId)).functionCalling !== true) return { fallback: true };
    if (Object.values(tools).some(t => (t as { type?: string } | undefined)?.type === 'provider')) return { fallback: true };

    const subagentVisionInput = await resolveSubagentVisionInput(executionModelString, savedContext?.visionInput);
    const subCtx: ToolExecutionContext = {
        threadId: threadId ?? savedContext?.threadId ?? '',
        messageId: context?.subagentMessageId ?? parentMessageId ?? savedContext?.messageId ?? '',
        sessionId: `subagent:${task.id}`,
        source: savedContext?.source,
        visionInput: subagentVisionInput,
    };
    const statelessResponsesOptions = await getStatelessResponsesProviderOptions(executionModelString);
    // A Task call's own reasoning_effort applies to the inherited model too.
    const reasoningOptions =
        preferredModel || task.reasoningEffortFromCaller ? await getReasoningProviderOptions(executionModelString, task.reasoningEffort) : undefined;
    if (reasoningOptions) notes.push(`Reasoning effort: ${task.reasoningEffort}`);
    labelSubagentContext(context, executionModelString, reasoningOptions ? task.reasoningEffort : undefined);
    const subagentProviderOptions = mergeProviderOptions(statelessResponsesOptions as Record<string, JSONObject> | undefined, reasoningOptions);
    const subagentServiceTierHeader = await resolveSubagentServiceTierHeader(executionModelString, task.parentThreadId ?? threadId, task.agentProfileId);

    const traceMsgId = `sub_${task.id}`;
    const traceThreadId = threadId ?? task.parentThreadId ?? '';
    const execModelId = typeof executionModel === 'string' ? executionModel : executionModel.modelId;
    const execProvider = typeof executionModel === 'string' ? null : executionModel.provider;

    // G3c: the step's trigger config, which Go checks before it asks the step.
    let compactGate = null as { contextWindow: number; outputLimit?: number; threshold: number; overhead: number; keepRecent?: number } | null;
    const compactionStep = await (async () => {
        try {
            const settingsResult = databaseService.getSettings();
            const autoCompactSettings = resolveCompactionSettings(settingsResult ? JSON.parse(settingsResult.settingsData) : null, databaseService.getSqlite());
            if (!autoCompactSettings.enabled) return null;
            const capabilities = await resolveModelCapabilitiesFromString(executionModelString ?? execModelId ?? '');
            const contextWindow = effectiveContextWindow(contextLimitKey(parsedExec.providerId, execModelId ?? ''), capabilities.contextWindow);
            const summaryParsed = autoCompactSettings.summaryModel ? parseModelString(autoCompactSettings.summaryModel) : null;
            const summaryModel = (summaryParsed && (await getAIModelByProviderId(summaryParsed.providerId, summaryParsed.modelId))) || executionModel;
            const toolDefinitionTokens = estimateTokensFromText(JSON.stringify(tools));
            compactGate = {
                contextWindow,
                ...(typeof capabilities.maxOutputTokens === 'number' ? { outputLimit: capabilities.maxOutputTokens } : {}),
                threshold: autoCompactSettings.threshold,
                overhead: estimateTokensFromText(systemPrompt) + toolDefinitionTokens,
                // G3c: Go answers a due compact with nothing to compact itself (subagentNothingToCompact).
                ...(typeof autoCompactSettings.keepRecentMessages === 'number' ? { keepRecent: autoCompactSettings.keepRecentMessages } : {}),
            };
            return createSubagentCompactionStep({
                label: task.id,
                contextWindow,
                outputLimit: capabilities.maxOutputTokens,
                thresholdPercent: autoCompactSettings.threshold,
                keepRecentMessages: autoCompactSettings.keepRecentMessages,
                systemPrompt,
                toolDefinitionTokens,
                summaryModel,
            });
        } catch (error) {
            console.warn(`[Agent:AutoCompact ${task.id}] Disabled for this run: ${error instanceof Error ? error.message : String(error)}`);
            return null;
        }
    })();

    // The run's ops see the subagent's tool hooks context, as executeAgent's loop does.
    toolHooksContext.setContext(subCtx);
    const inContext = AsyncLocalStorage.snapshot();
    const progress = context && onStreamProgress ? { context, onStreamProgress } : null;
    const native = goSubagentNativeTools({ threadId: subCtx.threadId, source: subCtx.source });
    const request: GoSubagentRequest = {
        runId: task.id,
        threadId: traceThreadId,
        providerId: parsedExec.providerId,
        modelId: parsedExec.modelId,
        provider: resolved.provider,
        ...(await goSubagentModelFlags(resolved.providerType, parsedExec.modelId, preferredModel !== null)),
        ...goSubagentSession(preferredModel !== null, parentModelContext?.threadId),
        systemPrompt,
        ...(process.env.ALMA_NODE_SUBAGENT_PROMPT === '1'
            ? {}
            : {
                  systemPromptInput: {
                      subagentType: task.subagentType,
                      agentProfileId: task.agentProfileId,
                      workspacePath: task.workspacePath,
                      skills: skillsSplit,
                  },
              }),
        prompt: task.prompt,
        tools: await toolSchemas(tools, undefined, native ? { safetyMode: native.safetyMode, allowed: native.allowed } : undefined),
        ...(native
            ? {
                  nativeTools: native.config,
                  overflowDir: native.overflowDir,
                  bashContext: { threadId: subCtx.threadId, messageId: subCtx.messageId },
              }
            : {}),
        ...(subagentProviderOptions ? { providerOptions: subagentProviderOptions } : {}),
        headers: withSessionHeader(subagentServiceTierHeader as Record<string, string> | undefined, subagentSessionId(traceThreadId, task.id)) ?? {},
        visionInput: subagentVisionInput,
        maxSteps: resolveSubagentMaxSteps(task),
        compaction: !!compactionStep,
        ...(compactionStep && compactGate && goTaskFinishOn() ? { compactGate } : {}),
        progress: !!progress,
        ...(progress ? { deltaThreadId: progress.context.threadId, deltaMessageId: progress.context.subagentMessageId } : {}),
    };
    const state: RunState = {
        task,
        threadId,
        inContext,
        progress,
        abortSignal,
        traceMsgId,
        traceThreadId,
        execModelId: execModelId ?? null,
        execProvider,
        executionModelString,
        notes,
        lastMessage: null,
        started: false,
        goFinish: false,
        streamErrored: false,
        handlers: {
            tools,
            visitRearview: visitRearviewForTools,
            cleanToolResult,
            bashGate: bashApprovalGate,
            bashStream: (toolCallId, chunk) => getBashStreamingInfo()?.onStream(toolCallId, -1, chunk),
            ...(compactionStep ? { compact: args => compactionStep(args as Parameters<typeof compactionStep>[0]) } : {}),
        },
    };
    runs.set(task.id, state);
    // go-bridge(task-event): the run's progress events may come pushed on the bridge socket.
    return {
        request: toWire(request),
        eventPush: true,
        // G3c: a native Bash's output chunks come pushed as bash_stream events, and Go writes the run's record on its copy and pushes it.
        ...(goTaskFinishOn() ? { bashStreamPush: true, recordPush: true } : {}),
        ...(goTaskFinishOn()
            ? {
                  goFinish: {
                      model: state.execModelId,
                      providerId: state.execProvider,
                      usageModel: executionModelString,
                      usageThreadId: task.parentThreadId ?? threadId ?? null,
                  },
              }
            : {}),
    };
}

/**
 * G3c step 3 (go-bridge(task-setup)): run-setup's per-turn half, sent with
 * prepare (nativeTools.task.setup) so Go builds an inherited-model run's
 * SubagentRequest itself (server-go/internal/turns/task_setup.go) — the
 * toolset, the system prompt and the request around them — and pushes a
 * `setup` event in place of the run-setup call. What only Node reads is
 * here: the parent model and its provider, capabilities, vision, provider
 * options, the native tools config, the compaction trigger, the built-in
 * tools' catalog keys and native tags, run_script's definition, the tool
 * objects' token estimate per subagent type, the skills split. null: every
 * run asks run-setup (ALMA_NODE_TASK_SETUP=1, the kill switch, a preferred
 * or plugin model, anything not exactly reproducible).
 */
// A turn whose Task setup stays with run-setup says why, when bridge tracing is on.
function skipSetup(why: string): null {
    if (process.env.ALMA_GO_BRIDGE_TRACE === '1') console.log(`[GoTaskRun] task setup left to run-setup (${why})`);
    return null;
}

export async function goTaskSetupTemplate(threadId: string): Promise<Body | null> {
    if (!goTaskFinishOn() || process.env.ALMA_NODE_TASK_SETUP === '1' || process.env.ALMA_NODE_SUBAGENT_PROMPT === '1') return skipSetup('kill switch');
    if (!goSubagentsEnabled() || !builtInToolsInGo() || !threadId) return skipSetup('go subagents or built-ins off');
    const model = await resolveCurrentModel(threadId);
    if (!model || typeof model === 'string') return skipSetup('no model');
    const parentModelContext = getCurrentModelContext(threadId);
    if (!parentModelContext || parentModelContext.model !== model) return skipSetup('parent model context');
    const executionModelString = `${parentModelContext.providerId}:${parentModelContext.modelId}`;
    const parsedExec = parseModelString(executionModelString);
    if (!parsedExec || providerRegistry.isPluginProvider(parsedExec.providerId)) return skipSetup('plugin provider');
    const resolved = resolveGoSubagentProvider(parsedExec.providerId);
    if ('blocker' in resolved) return skipSetup('provider blocker');
    if ((await resolveModelCapabilities(parsedExec.providerId, parsedExec.modelId)).functionCalling !== true) return skipSetup('no function calling');
    const savedContext = toolHooksContext.getContext();
    const native = goSubagentNativeTools({ threadId, source: savedContext?.source });
    const nativeOpts = native ? { safetyMode: native.safetyMode, allowed: native.allowed } : undefined;

    // The tools of every subagent type: built-ins by catalog key, run_script's definition but its description.
    const tools: Record<string, Body> = {};
    let runScript: Body | undefined;
    const tokens: Record<string, number> = {};
    for (const type of Object.keys(SUBAGENT_TOOL_SETS)) {
        const set = getToolsForSubagent(type as TaskRecord['subagentType']);
        if (Object.values(set).some(t => (t as { type?: string } | undefined)?.type === 'provider')) return skipSetup('provider tool');
        for (const [name, t] of Object.entries(set)) {
            if (name === 'run_script') {
                if (!runScript) {
                    const [entry] = await toolSchemas({ run_script: t }, undefined, nativeOpts);
                    if (!entry) return skipSetup('run_script schema');
                    const { description: _d, ...rest } = entry;
                    runScript = rest;
                }
                continue;
            }
            if (tools[name]) continue;
            const [entry] = await toolSchemas({ [name]: t }, undefined, nativeOpts, builtinToolKey);
            if (!entry || typeof entry.builtin !== 'string') return skipSetup('tool not in the catalog');
            tools[name] = entry.native ? { builtin: entry.builtin, native: entry.native } : { builtin: entry.builtin };
        }
        tokens[type] = toolDefinitionTokens(type, set);
    }

    const visionInput = await resolveSubagentVisionInput(executionModelString, savedContext?.visionInput);
    const providerOptions = mergeProviderOptions((await getStatelessResponsesProviderOptions(executionModelString)) as Record<string, JSONObject> | undefined, undefined);
    const headers = await resolveSubagentServiceTierHeader(executionModelString, threadId, undefined);
    // The compaction trigger for a model id (run-setup's execModelId).
    let autoCompact: ReturnType<typeof resolveCompactionSettings>;
    let capabilities: Awaited<ReturnType<typeof resolveModelCapabilitiesFromString>> | null = null;
    try {
        const settingsResult = databaseService.getSettings();
        autoCompact = resolveCompactionSettings(settingsResult ? JSON.parse(settingsResult.settingsData) : null, databaseService.getSqlite());
        if (autoCompact.enabled) {
            capabilities = await resolveModelCapabilitiesFromString(executionModelString);
            const summaryParsed = autoCompact.summaryModel ? parseModelString(autoCompact.summaryModel) : null;
            if (summaryParsed) await getAIModelByProviderId(summaryParsed.providerId, summaryParsed.modelId);
        }
    } catch {
        return skipSetup('compaction settings'); // run-setup's catch turns compaction off and logs it: left to run-setup
    }
    const compactFor = (modelId: string): Body | undefined =>
        capabilities
            ? {
                  contextWindow: effectiveContextWindow(contextLimitKey(parsedExec.providerId, modelId), capabilities.contextWindow),
                  ...(typeof capabilities.maxOutputTokens === 'number' ? { outputLimit: capabilities.maxOutputTokens } : {}),
                  threshold: autoCompact.threshold,
                  ...(typeof autoCompact.keepRecentMessages === 'number' ? { keepRecent: autoCompact.keepRecentMessages } : {}),
              }
            : undefined;
    const common = {
        threadId,
        providerId: parsedExec.providerId,
        modelId: parsedExec.modelId,
        provider: resolved.provider,
    };
    const extra = {
        ...(native ? { nativeTools: native.config, overflowDir: native.overflowDir } : {}),
        ...(providerOptions ? { providerOptions } : {}),
        ...(headers ? { headers } : {}),
        visionInput,
    };
    const compact = compactFor(model.modelId ?? '');

    // The Task naming the parent's own model (resolvePreferredBuiltinModel's lane); a reasoning effort is run-setup's.
    let preferred: Body | undefined;
    if (!goSubagentPreferredBlocker(resolved.providerType, true)) {
        const pm = (await getAIModelByProviderId(parsedExec.providerId, parsedExec.modelId, { usage: false })) as { modelId?: string; provider?: string } | string | null;
        if (pm && typeof pm !== 'string') {
            const pc = compactFor(pm.modelId ?? '');
            preferred = {
                model: executionModelString,
                base: {
                    ...common,
                    ...(await goSubagentModelFlags(resolved.providerType, parsedExec.modelId, true)),
                    ...goSubagentSession(true, parentModelContext.threadId),
                    ...extra,
                },
                ...(pc ? { compact: pc } : {}),
                goFinish: { model: pm.modelId ?? null, providerId: pm.provider ?? null, usageModel: executionModelString },
            };
        }
    }
    const coder = await resolveCoderExecutionStrategy({ subagentType: 'coder' } as TaskRecord);
    return {
        base: {
            ...common,
            ...(await goSubagentModelFlags(resolved.providerType, parsedExec.modelId, false)),
            ...goSubagentSession(false, parentModelContext.threadId),
            ...extra,
        },
        tools,
        ...(runScript ? { runScript } : {}),
        tokens,
        skills: skillsManager.subagentSplit(),
        ...(compact ? { compact } : {}),
        goFinish: { model: model.modelId ?? null, providerId: model.provider ?? null, usageModel: executionModelString },
        ...(preferred ? { preferred } : {}),
        coder: coder.kind === 'builtin' && !coder.warning,
        // Settings → Agents' step budget; a record's own maxSteps (a Task call's max_steps) wins in task_setup.go.
        maxSteps: getManagedAgentsSettings().subagentMaxSteps,
    };
}

// estimateTokensFromText(JSON.stringify(tools)) per subagent type, while its tool objects stay the same.
const toolTokenCache = new Map<string, { refs: unknown[]; runScript: string; tokens: number }>();
function toolDefinitionTokens(type: string, set: Record<string, unknown>): number {
    const refs = Object.entries(set)
        .filter(([k]) => k !== 'run_script')
        .map(([, v]) => v);
    const rs = (set.run_script as { description?: unknown } | undefined)?.description;
    const runScript = typeof rs === 'string' ? rs : String(!!set.run_script);
    const hit = toolTokenCache.get(type);
    if (hit && hit.runScript === runScript && hit.refs.length === refs.length && hit.refs.every((r, i) => r === refs[i])) return hit.tokens;
    const tokens = estimateTokensFromText(JSON.stringify(set));
    toolTokenCache.set(type, { refs, runScript, tokens });
    return tokens;
}

// A pushed setup's Node state is made asynchronously; the run's later ops wait for it.
const pendingSetups = new Map<string, Promise<unknown>>();

/** JSON's view with null fields left out, keys sorted: what a request means to Go. */
function canonical(v: unknown): unknown {
    if (Array.isArray(v)) return v.map(canonical);
    if (v && typeof v === 'object') {
        const out: Record<string, unknown> = {};
        for (const k of Object.keys(v).sort()) {
            const x = (v as Body)[k];
            if (x !== null && x !== undefined) out[k] = canonical(x);
        }
        return out;
    }
    return v;
}

function setupDiff(node: unknown, go: unknown, path = ''): string[] {
    if (JSON.stringify(node) === JSON.stringify(go)) return [];
    if (node && go && typeof node === 'object' && typeof go === 'object' && !Array.isArray(node) && !Array.isArray(go)) {
        const keys = new Set([...Object.keys(node), ...Object.keys(go)]);
        return [...keys].flatMap(k => setupDiff((node as Body)[k], (go as Body)[k], `${path}.${k}`));
    }
    if (Array.isArray(node) && Array.isArray(go) && node.length === go.length) return node.flatMap((n, i) => setupDiff(n, go[i], `${path}[${i}]`));
    return [path || '.'];
}

/**
 * G3c step 3: a `setup` event Go pushed in place of run-setup — the run's
 * Node state (its handlers and contexts) made as run-setup makes it, in the
 * turn's tool context; Node's request is checked against the one Go built.
 */
export function goTaskSetupPushed(taskId: string, ev: Body, inTurn: ((fn: () => Promise<Body>) => Promise<Body>) | null): void {
    const made = (async () => {
        if (!inTurn) {
            console.error(`[GoTaskRun] setup mismatch ${taskId}: the turn is gone`);
            return;
        }
        const answer = await inTurn(() =>
            goTaskRunSetup({ taskId, fields: ev.fields, toolCallId: ev.toolCallId, subagentMessageId: ev.subagentMessageId }).catch(
                (err): Body => ({ error: err instanceof Error ? err.message : String(err) })
            )
        );
        if (!answer.request) {
            console.error(`[GoTaskRun] setup mismatch ${taskId}: run-setup answers ${JSON.stringify(answer)}`);
            return;
        }
        const node = JSON.parse(JSON.stringify(answer.request)) as Body;
        delete node.systemPromptInput;
        const diff = [
            ...setupDiff(canonical(node), canonical(ev.request), 'request'),
            ...setupDiff(canonical(answer.goFinish ?? null), canonical(ev.goFinish ?? null), 'goFinish'),
        ];
        if (diff.length > 0) console.error(`[GoTaskRun] setup mismatch ${taskId}: ${diff.slice(0, 8).join(', ')}`);
    })().catch(err => console.error(`[GoTaskRun] setup mismatch ${taskId}:`, err));
    pendingSetups.set(taskId, made);
    void made.finally(() => {
        if (pendingSetups.get(taskId) === made) pendingSetups.delete(taskId);
    });
}

const recordAnswer = (taskId: string): Body => {
    const t = getTask(taskId);
    return { ...(t?.status !== undefined ? { status: t.status } : {}), createdAt: t?.createdAt, updatedAt: t?.updatedAt };
};

const fieldPairs = (body: Body): Array<[string, unknown]> =>
    (Array.isArray(body.fields) ? (body.fields as Array<{ k: string; v?: unknown }>) : []).map(f => [f.k, 'v' in f ? f.v : undefined]);

function startRun(state: RunState, body: Body): Body {
    const id = state.task.id;
    rearview.begin(`agent:${id}`, 'agent', state.threadId ?? state.task.parentThreadId ?? null);
    // The record Go built, then updateTaskStatus(running) (Go synced the crew run).
    state.task = adoptTaskFields(id, fieldPairs({ fields: body.base }));
    adoptTaskFields(id, fieldPairs(body));
    const { task } = state;
    // A background start answers the record as executeAgent left it before its first await.
    const answer = recordAnswer(id);
    for (const note of state.notes) appendTaskMessage(task.id, 'system', note);
    state.notes = [];
    state.goFinish = body.goFinish === true;
    if (!state.goFinish) {
        agentTracingService.start({
            messageId: state.traceMsgId,
            threadId: state.traceThreadId,
            surface: 'subagent',
            model: state.execModelId,
            providerId: state.execProvider,
        });
    }
    if (body.background === true) state.settle = trackGoAgentRun(task.id);
    console.info(`[Subagent ${task.id}] runs in Go (Go drives the task)`);
    // The parent's abort stops the run in Go, as runSubagentInGo's does.
    if (state.abortSignal) {
        const onAbort = () => void cancelGoSubagentRun(task.id).catch(err => console.warn('[GoTaskRun] cancel failed:', err));
        state.onAbort = onAbort;
        if (state.abortSignal.aborted) onAbort();
        else state.abortSignal.addEventListener('abort', onAbort, { once: true });
    }
    state.started = true;
    return answer;
}

function endRun(state: RunState | undefined, taskId: string, result: TaskResult): void {
    if (state?.started) rearview.end(`agent:${taskId}`, result.success ? '✓' : '!');
    if (state?.onAbort) state.abortSignal?.removeEventListener('abort', state.onAbort);
    state?.settle?.({ success: result.success, result: result.result, ...(result.error !== undefined ? { error: result.error } : {}) });
    clearSubagentActivity(taskId);
    runs.delete(taskId);
}

function handleEvent(state: RunState, ev: Body): void {
    const { task, progress } = state;
    switch (ev.type) {
        case 'added':
            touchSubagentActivity(task.id);
            state.lastMessage = ev.message as UIMessage;
            progress?.onStreamProgress('subagent_message_added', { context: progress.context, message: state.lastMessage });
            return;
        case 'delta':
            touchSubagentActivity(task.id);
            progress?.onStreamProgress('subagent_message_delta', { context: progress.context, deltas: (ev.deltas as any[]) ?? [] });
            return;
        case 'tool':
            touchSubagentActivity(task.id);
            appendTaskMessage(task.id, 'tool', String(ev.text ?? ''));
            return;
        case 'step':
            touchSubagentActivity(task.id);
            // The AI SDK ends a step its stream errored without onStepFinish.
            if ((ev.step as { finishReason?: string } | undefined)?.finishReason !== 'error') {
                agentTracingService.recordStep(state.traceMsgId, ev.step as any);
            }
            return;
        case 'stream_error': {
            const error = goSubagentError(ev.error as GoSubagentEnd['error']);
            state.streamErrored = true;
            console.error('[Subagent] Stream error:', error);
            agentTracingService.recordError(state.traceMsgId, error);
            return;
        }
        // G3c: a native Bash's output chunk, pushed in place of call:bash op=stream.
        case 'bash_stream': {
            touchSubagentActivity(task.id);
            const chunk = {
                ...(typeof ev.stdout === 'string' && ev.stdout ? { stdout: ev.stdout } : {}),
                ...(typeof ev.stderr === 'string' && ev.stderr ? { stderr: ev.stderr } : {}),
            };
            try {
                state.handlers.bashStream?.(String(ev.toolCallId ?? ''), chunk);
            } catch (err) {
                console.warn('[GoSubagent] bash stream failed:', err);
            }
            return;
        }
        // go-bridge(task-finish): the run's end, pushed in place of the finish op.
        case 'finish':
            finishRun(state, ev);
            return;
    }
}

/** executeAgent's recordAuxUsage of the run (purpose 'subagent'). */
function recordRunUsage(state: RunState, end: GoSubagentEnd): void {
    try {
        const total = end.totalUsage;
        recordAuxUsage(
            { purpose: 'subagent', modelString: state.executionModelString ?? 'unknown', threadId: state.task.parentThreadId ?? state.threadId ?? null },
            total && (total.inputTokens || total.outputTokens)
                ? {
                      inputTokens: total.inputTokens ?? 0,
                      outputTokens: total.outputTokens ?? 0,
                      cachedInputTokens: total.inputTokenDetails?.cacheReadTokens ?? 0,
                      cacheWriteInputTokens: total.inputTokenDetails?.cacheWriteTokens ?? 0,
                      reasoningTokens: total.outputTokenDetails?.reasoningTokens ?? 0,
                      totalTokens: (total.inputTokens ?? 0) + (total.outputTokens ?? 0),
                  }
                : null
        );
    } catch (err) {
        console.warn('[Subagent] Failed to record run usage:', err);
    }
}

/** executeAgent from Go's end on, except the record (Go writes it). */
function finishRun(state: RunState, body: Body): Body {
    const { task, progress } = state;
    const end = (body.end ?? {}) as GoSubagentEnd;
    if (Array.isArray(end.rearview) && end.rearview.length > 0) {
        try {
            state.handlers.visitRearview?.(end.rearview);
        } catch (err) {
            console.warn('[GoSubagent] rearview visits failed:', err);
        }
    }
    if (end.finalMessage) state.lastMessage = end.finalMessage as UIMessage;
    // go-bridge(task-finish): Go finalized the trace and wrote the usage row.
    const traced = !state.goFinish;
    if (body.success === true) {
        if (traced) agentTracingService.finalize(state.traceMsgId, { status: 'completed' });
        progress?.onStreamProgress('subagent_message_completed', { context: progress.context, deltas: [], finalMessage: state.lastMessage ?? undefined });
        const finalText = String(body.finalText ?? '');
        const steps = (end.steps ?? { count: 0, toolNames: [] }) as NonNullable<GoSubagentEnd['steps']>;
        const subFinishReason = steps.count > 0 ? (steps.rawFinishReason ?? undefined) : undefined;
        const subFinishReasonNormalized = steps.count > 0 ? (steps.finishReason ?? undefined) : undefined;
        const subProviderResponseId = steps.count > 0 ? (steps.responseId ?? undefined) : undefined;
        const lastUsage = steps.count > 0 ? steps.usage : undefined;
        const subUsage = lastUsage
            ? {
                  promptTokens: lastUsage.inputTokens ?? 0,
                  completionTokens: lastUsage.outputTokens ?? 0,
                  totalTokens: lastUsage.totalTokens ?? 0,
                  cachedInputTokens: lastUsage.inputTokenDetails?.cacheReadTokens,
              }
            : undefined;
        if (traced) recordRunUsage(state, end);
        if (traced) {
            agentTracingService.finalize(state.traceMsgId, {
                status: 'completed',
                ...(subFinishReason ? { fallbackReason: subFinishReason, fallbackReasonNormalized: subFinishReasonNormalized, fallbackSource: 'finish' } : {}),
            });
        }
        fireSubagentDidCompleteHook(task, state.threadId, {
            success: true,
            message: state.lastMessage ?? undefined,
            content: finalText,
            finishReason: subFinishReason,
            finishReasonNormalized: subFinishReasonNormalized,
            providerResponseId: subProviderResponseId,
            usage: subUsage,
        });
        return {};
    }
    // The failure: Go described it (describeFailure); the stack is the Error
    // executeAgent would have caught.
    const failure = (body.failure ?? {}) as {
        name?: string;
        message?: string;
        isAbort?: boolean;
        cause?: GoSubagentEnd['error'];
        thrown?: GoSubagentEnd['error'];
        lastToolCall?: { name: string; state?: string; input?: string };
        toolCallCount?: number;
    };
    const cause = goSubagentError(failure.cause);
    const thrown = goSubagentError(failure.thrown);
    // go-bridge(task-finish): Go made the stack.
    const stack = traced ? (cause.stack ? cause.stack.split('\n').slice(0, 12).join('\n') : undefined) : str(body.stack);
    const errorMessage = String(failure.message ?? '');
    const isAbortError = failure.isAbort === true;
    const abortSignal = state.abortSignal;
    const signalState = abortSignal
        ? `aborted=${abortSignal.aborted}${abortSignal.aborted && abortSignal.reason ? ` reason=${String(abortSignal.reason).slice(0, 200)}` : ''}`
        : 'none';
    const lastToolCall = failure.lastToolCall;
    appendTaskMessage(
        task.id,
        'system',
        `❌ ${failure.name}: ${errorMessage}` +
            `\nabort signal: ${signalState}` +
            (lastToolCall ? `\nlast tool call: #${failure.toolCallCount} ${lastToolCall.name} (${lastToolCall.state}) ${lastToolCall.input ?? ''}` : '') +
            (stack ? `\n${stack}` : '')
    );
    if (traced) {
        agentTracingService.finalize(state.traceMsgId, {
            status: isAbortError ? 'aborted' : 'error',
            fallbackSource: isAbortError ? 'abort' : 'error',
            ...(isAbortError ? {} : { errorName: progress && state.streamErrored ? 'Error' : thrown.name, errorMessage }),
        });
    }
    const lastMessage = state.lastMessage;
    if (progress && !lastMessage) {
        // A run stopped before its first message still ends its stream:
        // without the completed frame the card stays "Streaming".
        progress.onStreamProgress('subagent_message_completed', { context: progress.context, deltas: [] });
    } else if (progress && lastMessage) {
        const fixedParts = (lastMessage.parts || []).map(part => {
            const p = part as { type?: string; state?: string };
            if (p.type?.startsWith('tool-') && (p.state === 'input-available' || p.state === 'input-streaming')) {
                return { ...part, state: 'output-error', errorText: errorMessage } as UIPart;
            }
            return part;
        });
        progress.onStreamProgress('subagent_message_completed', {
            context: progress.context,
            deltas: [],
            finalMessage: { ...lastMessage, parts: fixedParts } as UIMessage,
        });
    }
    fireSubagentDidCompleteHook(task, state.threadId, { success: false, message: lastMessage ?? undefined, content: errorMessage });
    return stack ? { stack } : {};
}

/** The record op (and, G3c, the pushed record event): Node's map takes Go's write. */
function applyRecord(taskId: string, state: RunState | undefined, body: Body): Body {
    const run = () => {
        let answer: Body | undefined;
        if (body.start === true) {
            if (!state) throw new Error(`no run for task ${taskId}`);
            answer = startRun(state, body);
        } else {
            adoptTaskFields(taskId, fieldPairs(body));
            // A steer or parent stream timeout moved the foreground run to the
            // background (task_run.go promote): tracked as a background start is,
            // and detached from the old attempt's abortSignal (thread-wide Stop
            // still reaches Go via StopThreadSubagents).
            if (body.background === true && state?.started && !state.settle) {
                if (state.onAbort) {
                    state.abortSignal?.removeEventListener('abort', state.onAbort);
                    state.onAbort = undefined;
                }
                state.settle = trackGoAgentRun(taskId);
            }
        }
        if (body.result && typeof body.result === 'object') {
            const result = body.result as TaskResult;
            if (body.crewResult === true) syncTaskResultToCrew(taskId, result);
            notifyTaskCompletion(taskId, result);
            endRun(state, taskId, result);
        }
        return answer ?? recordAnswer(taskId);
    };
    try {
        return state ? state.inContext(run) : run();
    } catch (error) {
        return { error: error instanceof Error ? error.message : String(error) };
    }
}

/** /__alma_go/turn/task-run: one op of a run Go drives. */
export async function goTaskRunOp(body: Body): Promise<Body> {
    const taskId = str(body.taskId);
    const op = str(body.op);
    if (!taskId || !op) return { error: 'taskId and op are required' };
    const pending = pendingSetups.get(taskId);
    if (pending) await pending;
    const state = runs.get(taskId);
    if (op === 'record') return applyRecord(taskId, state, body);
    // G3c: Go wrote the record on its copy and pushed the write.
    if (op === 'event' && (body.event as Body | undefined)?.type === 'record') {
        const res = applyRecord(taskId, state, body.event as Body);
        if (res.error) console.warn(`[GoTaskRun] record ${taskId}: ${String(res.error)}`);
        return {};
    }
    if (!state) return { error: `no run for task ${taskId}` };
    if (op === 'call') {
        touchSubagentActivity(taskId);
        return state.inContext(async () => {
            try {
                return (await answerGoSubagentCall(String(body.callOp ?? ''), body.req, state.handlers, state.abortSignal)) as Body;
            } catch (err) {
                return { error: err instanceof Error ? err.message : String(err) };
            }
        });
    }
    if (op === 'event') {
        state.inContext(() => handleEvent(state, (body.event ?? {}) as Body));
        return {};
    }
    if (op === 'finish') {
        return state.inContext(() => finishRun(state, body));
    }
    return { error: `unknown task-run op ${op}` };
}
