import clsx from "clsx";
import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, CheckCircle2, ChevronDown, ChevronRight, Cpu, FlaskConical, Languages, Mic2, Save, ShieldAlert } from "lucide-react";
import { api, type TranslateConfig, type TranslateLanguage, type TranslateSettings } from "../lib/api";
import { Alert, Button, Card, CardBody, CardHeader, Collapsible, Field, Input, Segmented, Select, Spinner, Switch, Textarea, useToast } from "./ui";

const models = [
  { id: "qwen3.8-livetranslate-flash-realtime", name: "Qwen3.8 LiveTranslate", note: "阿里云百炼 · 自动识别 60 种语言，支持 29 种语音输出与实时声音复刻" },
  { id: "doubao-ast-2.0", name: "豆包同声传译 2.0", note: "火山引擎 · 48 语种 + 9 种方言 · S2S 16 语种 0 样本实时声音复刻 · 支持中英互译与热词术语" },
];

const qwenVoices = [
  { id: "Tina", name: "Tina 甜甜（温暖女声 · 默认）" },
  { id: "Cherry", name: "Cherry 芊悦（清亮女声）" },
  { id: "Nofish", name: "Nofish 不吃鱼（个性音色）" },
];

const doubaoTTSResources = [
  { id: "seed-tts-2.0", name: "语音合成 2.0 精品音色（seed-tts-2.0）" },
  { id: "seed-tts-1.0", name: "语音合成 1.0 精品音色（seed-tts-1.0）" },
  { id: "seed-icl-2.0", name: "声音复刻 2.0 音色（seed-icl-2.0 · 自动启用复刻标记）" },
  { id: "seed-icl-1.0", name: "声音复刻 1.0 音色（seed-icl-1.0 · 自动启用复刻标记）" },
];

const QWEN_BEIJING_PUBLIC = "wss://dashscope.aliyuncs.com/api-ws/v1/realtime";
const QWEN_SINGAPORE_PUBLIC = "wss://dashscope-intl.aliyuncs.com/api-ws/v1/realtime";
const DOUBAO_ENDPOINT = "wss://openspeech.bytedance.com/api/v4/ast/v2/translate";
const isDoubaoModel = (m: string) => m.includes("doubao") || m.includes("ast");
const isBailianURL = (u: string) => /aliyuncs\.com|alibabacloud\.com/i.test(u);

type EndpointMode = "auto" | "cn-beijing" | "ap-southeast-1" | "custom";
const regionURL = /^wss:\/\/([^./]+)\.(ap-southeast-1|cn-beijing)\.maas\.aliyuncs\.com\/api-ws\/v1\/realtime$/;

const buildRegionURL = (workspace: string, region: "cn-beijing" | "ap-southeast-1") =>
  workspace.trim()
    ? `wss://${workspace.trim()}.${region}.maas.aliyuncs.com/api-ws/v1/realtime`
    : region === "ap-southeast-1"
      ? QWEN_SINGAPORE_PUBLIC
      : QWEN_BEIJING_PUBLIC;

function endpointMode(url: string): EndpointMode {
  if (!url || url === DOUBAO_ENDPOINT) return "auto";
  if (url === QWEN_BEIJING_PUBLIC) return "cn-beijing";
  if (url === QWEN_SINGAPORE_PUBLIC) return "ap-southeast-1";
  const m = url.match(regionURL);
  return m ? (m[2] as EndpointMode) : "custom";
}

function phrasesToText(phrases?: Record<string, string>): string {
  if (!phrases) return "";
  return Object.entries(phrases)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}

function textToPhrases(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line) continue;
    const idx = line.includes("=") ? line.indexOf("=") : line.indexOf("->");
    if (idx <= 0) continue;
    const sepLen = line[idx] === "=" ? 1 : 2;
    const k = line.slice(0, idx).trim();
    const v = line.slice(idx + sepLen).trim();
    if (k && v) out[k] = v;
  }
  return out;
}

function hotWordsToText(words?: string[]): string {
  return (words ?? []).join("\n");
}

function textToHotWords(text: string): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (const part of text.split(/[\r\n,，]+/)) {
    const w = part.trim();
    if (!w || seen.has(w)) continue;
    seen.add(w);
    out.push(w);
  }
  return out;
}

function translateUrlSlot(model: string, customModel: boolean, mode: EndpointMode): string {
  if (customModel) return model;
  if (isDoubaoModel(model)) return mode === "custom" ? `${model}@custom` : model;
  if (mode === "auto") return model;
  return `${model}@${mode}`;
}

function QwenTranslateGuide() {
  return (
    <div className="rounded-2xl bg-info/8 px-3.5 py-3 text-xs leading-relaxed text-fg ring-1 ring-info/20">
      <p className="font-semibold text-info">怎么获取 Qwen 的业务空间 ID（WorkspaceId）与 API Key：</p>
      <ol className="mt-1.5 list-decimal space-y-1 pl-4 text-muted">
        <li>
          登录{" "}
          <a
            href="https://bailian.console.aliyun.com/cn-beijing/model/market"
            target="_blank"
            rel="noreferrer"
            className="font-medium text-accent underline underline-offset-2"
          >
            阿里云百炼控制台
          </a>
          （需先登录阿里云账号）。
        </li>
        <li>
          查看页面右上角当前<strong>地区</strong>（华北2 北京 / 新加坡），点击地区左侧的<strong>「默认业务空间」</strong>下拉菜单，复制<strong>「业务空间 ID」</strong>旁的 <code className="font-mono">ws-xxxxxxxx</code> 填入（选择北京或新加坡时为必填）。
        </li>
        <li>
          在页面左下角点击<strong>「API-KEY」</strong>，即可创建并复制 API Key；<strong>华北2（北京）与新加坡（国际站）的业务空间 ID 和 API Key 独立分开保存，互不共享</strong>。
        </li>
      </ol>
    </div>
  );
}

function DoubaoTranslateGuide() {
  return (
    <div className="rounded-2xl bg-info/8 px-3.5 py-3 text-xs leading-relaxed text-fg ring-1 ring-info/20">
      <p className="font-semibold text-info">豆包同声传译 2.0 开通与配置指南：</p>
      <p className="mt-1 text-muted">使用豆包同声翻译模型前，请确认你的豆包账号已提前开通「同声传译 2.0」服务：</p>
      <ol className="mt-1.5 list-decimal space-y-1 pl-4 text-muted">
        <li>
          登录{" "}
          <a
            href="https://console.volcengine.com/speech/new/"
            target="_blank"
            rel="noreferrer"
            className="font-medium text-accent underline underline-offset-2"
          >
            火山引擎豆包语音控制台
          </a>
          （需先登录火山引擎账号）。
        </li>
        <li>
          <strong>开通服务</strong>：在页面左下角进入<strong>「开发者」→「开通管理」</strong>，找到并开通<strong>「同声传译 2.0」</strong>。
        </li>
        <li>
          <strong>获取 API Key</strong>：在左下角进入<strong>「开发者」→「API Key」</strong>创建并复制密钥，填入下方输入框即可（无需填写旧版 APP ID）。
        </li>
      </ol>
    </div>
  );
}

const fields = (d: TranslateConfig): TranslateConfig => ({
  enabled: d.enabled ?? false,
  model: d.model || "qwen3.8-livetranslate-flash-realtime",
  url: d.url || "",
  appId: d.appId || "",
  modelUrls: { ...(d.modelUrls ?? {}) },
  voiceClone: d.voiceClone ?? true,
  cloneFrequency: d.cloneFrequency === "always" ? "always" : "once",
  voice: d.voice || "Cherry",
  ttsResourceId: d.ttsResourceId || "seed-tts-2.0",
  speechRate: d.speechRate ?? 0,
  denoise: d.denoise ?? true,
  defaultListenTarget: d.defaultListenTarget || "zh",
  defaultSpeakTarget: d.defaultSpeakTarget || "en",
  defaultSourceLang: d.defaultSourceLang || "auto",
  defaultOrigVolume: d.defaultOrigVolume ?? 0.25,
  defaultTransVolume: d.defaultTransVolume ?? 1.0,
  showSubtitles: d.showSubtitles ?? true,
  phrases: d.phrases ? { ...d.phrases } : {},
  hotWords: d.hotWords ? [...d.hotWords] : [],
});

export function TranslateSection() {
  const toast = useToast();
  const qc = useQueryClient();
  const { data } = useQuery({ queryKey: ["translate"], queryFn: () => api.get<TranslateSettings>("/api/settings/translate") });
  const [form, setForm] = useState<TranslateConfig | null>(null);
  const [modelApiKeys, setModelApiKeys] = useState<Record<string, string | null>>({});
  const [mode, setMode] = useState<EndpointMode>("auto");
  const [workspace, setWorkspace] = useState("");
  const [regionWorkspaces, setRegionWorkspaces] = useState<Record<string, string>>({});
  const [customModel, setCustomModel] = useState(false);
  const [showLegacyAuth, setShowLegacyAuth] = useState(false);
  const [phrasesText, setPhrasesText] = useState("");
  const [hotWordsText, setHotWordsText] = useState("");
  const [busy, setBusy] = useState<"save" | "test" | null>(null);
  const [testResult, setTestResult] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    if (data && !form) {
      const f = fields(data);
      const isCustom = !models.some((it) => it.id === f.model);
      const m = isCustom ? "custom" : endpointMode(f.url);
      const wsMatch = f.url.match(regionURL);
      const bjWs = f.modelUrls?.[`${f.model}@cn-beijing`]?.match(regionURL)?.[1] ?? "";
      const sgWs = f.modelUrls?.[`${f.model}@ap-southeast-1`]?.match(regionURL)?.[1] ?? "";
      const initRegions: Record<string, string> = {};
      if (bjWs) initRegions["cn-beijing"] = bjWs;
      if (sgWs) initRegions["ap-southeast-1"] = sgWs;
      if (wsMatch?.[2]) initRegions[wsMatch[2]] = wsMatch[1];
      const ws = wsMatch?.[1] ?? (m === "cn-beijing" || m === "ap-southeast-1" ? initRegions[m] ?? "" : "");
      setForm(f);
      setMode(m);
      setWorkspace(ws);
      setRegionWorkspaces(initRegions);
      setCustomModel(isCustom);
      setShowLegacyAuth(!!f.appId);
      setPhrasesText(phrasesToText(f.phrases));
      setHotWordsText(hotWordsToText(f.hotWords));
    }
  }, [data, form]);

  if (!data || !form) {
    return (
      <Card className="flex h-40 items-center justify-center">
        <Spinner />
      </Card>
    );
  }

  const set = (patch: Partial<TranslateConfig>) => {
    setForm((prev) => (prev ? { ...prev, ...patch } : prev));
    setTestResult(null);
  };

  const isDoubao = isDoubaoModel(form.model);
  const allLangs: TranslateLanguage[] =
    data.supportedLanguages?.[form.model] ??
    data.supportedLanguages?.[isDoubao ? "doubao-ast-2.0" : "qwen3.8-livetranslate-flash-realtime"] ??
    [];
  const doubaoSources: TranslateLanguage[] = data.doubaoSourceLanguages ?? [];
  const doubaoAutoModes = doubaoSources.filter((l) => l.code === "auto" || l.code === "zhen");
  const doubaoCloneLangs = allLangs.filter((l) => l.voiceClone);
  const doubaoExtraLangs = allLangs.filter((l) => !l.voiceClone);
  const doubaoDialects = doubaoSources.filter((l) => l.dialect);

  // Target language list respects Doubao S2S zero-shot voice-cloning 16-language limit.
  const targetLangs = isDoubao && form.voiceClone ? doubaoCloneLangs : allLangs;

  const pickModel = (model: string) => {
    const nextIsDoubao = isDoubaoModel(model);
    const curSlot = translateUrlSlot(form.model, customModel, mode);
    const nextModelUrls: Record<string, string> = { ...(form.modelUrls ?? {}) };
    if (curSlot) nextModelUrls[curSlot] = form.url;
    if (customModel && form.model) nextModelUrls["__custom_model__"] = form.model;

    let restoredUrl = nextModelUrls[model] ?? "";
    let nextMode = endpointMode(restoredUrl);
    if (!nextIsDoubao) {
      const bjUrl = nextModelUrls[`${model}@cn-beijing`] ?? "";
      const sgUrl = nextModelUrls[`${model}@ap-southeast-1`] ?? "";
      const nextRegions: Record<string, string> = {};
      if (bjUrl.match(regionURL)?.[1]) nextRegions["cn-beijing"] = bjUrl.match(regionURL)![1];
      if (sgUrl.match(regionURL)?.[1]) nextRegions["ap-southeast-1"] = sgUrl.match(regionURL)![1];
      setRegionWorkspaces(nextRegions);
    }
    if (nextIsDoubao && isBailianURL(restoredUrl)) {
      restoredUrl = "";
      nextMode = "auto";
    } else if (!nextIsDoubao && restoredUrl.includes("bytedance.com")) {
      restoredUrl = "";
      nextMode = "auto";
    }
    setCustomModel(false);
    setMode(nextMode);
    setWorkspace(restoredUrl.match(regionURL)?.[1] ?? "");

    const nextAllLangs =
      data.supportedLanguages?.[model] ??
      data.supportedLanguages?.[nextIsDoubao ? "doubao-ast-2.0" : "qwen3.8-livetranslate-flash-realtime"] ??
      allLangs;
    const nextTargets = nextIsDoubao && form.voiceClone ? nextAllLangs.filter((l) => l.voiceClone) : nextAllLangs;
    const speakTarget =
      form.defaultSpeakTarget === "zhen" && nextIsDoubao
        ? "zhen"
        : nextTargets.some((l) => l.code === form.defaultSpeakTarget)
          ? form.defaultSpeakTarget
          : nextTargets.find((l) => l.code === "en")?.code || nextTargets[0]?.code || "en";
    const listenTarget =
      form.defaultListenTarget === "zhen" && nextIsDoubao
        ? "zhen"
        : nextTargets.some((l) => l.code === form.defaultListenTarget)
          ? form.defaultListenTarget
          : "zh";
    set({
      model,
      url: restoredUrl,
      modelUrls: nextModelUrls,
      defaultSpeakTarget: speakTarget,
      defaultListenTarget: listenTarget,
      voice: nextIsDoubao ? "" : form.voice || "Cherry",
    });
  };

  const enterCustomModel = () => {
    if (customModel) return;
    const curSlot = translateUrlSlot(form.model, false, mode);
    const nextModelUrls: Record<string, string> = { ...(form.modelUrls ?? {}), [curSlot]: form.url };
    const savedCustomName = nextModelUrls["__custom_model__"] ?? "";
    const savedCustomUrl = savedCustomName ? (nextModelUrls[savedCustomName] ?? "") : "";
    setCustomModel(true);
    setMode("custom");
    setWorkspace("");
    set({
      model: savedCustomName,
      url: savedCustomUrl,
      modelUrls: nextModelUrls,
    });
  };

  const toggleVoiceClone = (v: boolean) => {
    const patch: Partial<TranslateConfig> = { voiceClone: v };
    if (isDoubao && v) {
      if (form.defaultListenTarget !== "zhen" && !doubaoCloneLangs.some((l) => l.code === form.defaultListenTarget)) {
        patch.defaultListenTarget = "zh";
      }
      if (form.defaultSpeakTarget !== "zhen" && !doubaoCloneLangs.some((l) => l.code === form.defaultSpeakTarget)) {
        patch.defaultSpeakTarget = "en";
      }
    }
    set(patch);
  };

  const rawDerived = (data.derivedEndpoint || "").split("?")[0];
  const qwenAutoBase = rawDerived && isBailianURL(rawDerived) ? rawDerived : QWEN_BEIJING_PUBLIC;
  const pickMode = (m: EndpointMode) => {
    const prevSlot = translateUrlSlot(form.model, customModel, mode);
    const nextSlot = translateUrlSlot(form.model, customModel, m);
    const nextModelUrls = { ...(form.modelUrls ?? {}), [prevSlot]: form.url };
    setMode(m);
    if (m === "auto") {
      set({ url: "", modelUrls: nextModelUrls });
    } else if (m === "custom") {
      const savedCustomUrl = nextModelUrls[nextSlot] ?? "";
      set({ url: savedCustomUrl, modelUrls: nextModelUrls });
    } else {
      const savedRegionUrl = nextModelUrls[nextSlot] ?? "";
      const regionWs = regionWorkspaces[m] ?? savedRegionUrl.match(regionURL)?.[1] ?? "";
      setWorkspace(regionWs);
      setRegionWorkspaces((prev) => (regionWs ? { ...prev, [m]: regionWs } : prev));
      set({ url: regionWs ? buildRegionURL(regionWs, m) : "", modelUrls: nextModelUrls });
    }
  };
  const changeWorkspace = (id: string) => {
    setWorkspace(id);
    if (mode === "cn-beijing" || mode === "ap-southeast-1") {
      const urlVal = id ? buildRegionURL(id, mode) : "";
      const slot = `${form.model}@${mode}`;
      setRegionWorkspaces((prev) => ({ ...prev, [mode]: id }));
      set({
        url: urlVal,
        modelUrls: { ...(form.modelUrls ?? {}), [slot]: urlVal },
      });
    }
  };

  const keySlot = translateUrlSlot(form.model, customModel, mode);
  const currentApiKey = modelApiKeys[keySlot] ?? null;
  const currentKeyHint =
    data.modelKeyHints?.[keySlot] ?? (keySlot === form.model && form.model === data.model && data.hasOwnKey ? data.ownKeyHint : "");
  const hasCurrentOwnKey = !!currentKeyHint;
  const setCurrentApiKey = (v: string | null) => {
    setModelApiKeys((prev) => ({ ...prev, [keySlot]: v }));
    setTestResult(null);
  };

  const qwenExplicitUrl = form.url && (customModel || !form.url.includes("bytedance.com")) ? form.url : "";
  const effective = isDoubao
    ? (form.url || DOUBAO_ENDPOINT)
    : (qwenExplicitUrl || qwenAutoBase) + (qwenExplicitUrl.includes("model=") ? "" : `?model=${form.model}`);

  const payload = () => {
    const editedKeys: Record<string, string> = {};
    for (const [m, v] of Object.entries(modelApiKeys)) {
      if (v !== null) editedKeys[m] = v;
    }
    const nextModelUrls: Record<string, string> = { ...(form.modelUrls ?? {}) };
    const activeSlot = translateUrlSlot(form.model, customModel, mode);
    if (activeSlot) nextModelUrls[activeSlot] = form.url;
    if (customModel && form.model) nextModelUrls["__custom_model__"] = form.model;
    if (!customModel && !isDoubao) {
      if (regionWorkspaces["cn-beijing"] !== undefined) {
        const bj = regionWorkspaces["cn-beijing"].trim();
        nextModelUrls[`${form.model}@cn-beijing`] = bj ? buildRegionURL(bj, "cn-beijing") : "";
      }
      if (regionWorkspaces["ap-southeast-1"] !== undefined) {
        const sg = regionWorkspaces["ap-southeast-1"].trim();
        nextModelUrls[`${form.model}@ap-southeast-1`] = sg ? buildRegionURL(sg, "ap-southeast-1") : "";
      }
    }
    return {
      ...form,
      phrases: textToPhrases(phrasesText),
      hotWords: textToHotWords(hotWordsText),
      modelUrls: nextModelUrls,
      apiKey: currentApiKey === null ? undefined : currentApiKey,
      modelApiKeys: Object.keys(editedKeys).length > 0 ? editedKeys : undefined,
    };
  };

  const dirty =
    Object.values(modelApiKeys).some((v) => v !== null) ||
    JSON.stringify({ ...form, phrases: textToPhrases(phrasesText), hotWords: textToHotWords(hotWordsText) }) !== JSON.stringify(fields(data));

  const validateQwenWorkspace = (): boolean => {
    if (!isDoubao && !customModel && (mode === "cn-beijing" || mode === "ap-southeast-1") && !workspace.trim()) {
      toast.error("选择华北2（北京）或新加坡（国际站）时，业务空间 ID（WorkspaceId）为必填项");
      return false;
    }
    return true;
  };

  const save = async () => {
    if (!validateQwenWorkspace()) return;
    setBusy("save");
    try {
      const next = await api.put<TranslateSettings>("/api/settings/translate", payload());
      qc.setQueryData(["translate"], next);
      qc.invalidateQueries({ queryKey: ["translate-options"] });
      setForm(fields(next));
      setPhrasesText(phrasesToText(next.phrases));
      setHotWordsText(hotWordsToText(next.hotWords));
      setModelApiKeys({});
      toast.ok(next.enabled ? "同声翻译设置已保存" : "设置已保存");
    } catch (e) {
      toast.error((e as Error).message);
    } finally {
      setBusy(null);
    }
  };

  const test = async () => {
    if (!validateQwenWorkspace()) {
      setTestResult({ ok: false, text: "选择华北2（北京）或新加坡（国际站）时，请先填写必填的业务空间 ID（形如 ws-xxxxxxxx）" });
      return;
    }
    setBusy("test");
    setTestResult(null);
    try {
      const r = await api.post<{ latencyMs: number }>("/api/settings/translate/test", payload());
      setTestResult({ ok: true, text: `连接成功：${form.model}，建连耗时 ${r.latencyMs} ms` });
    } catch (e) {
      setTestResult({ ok: false, text: (e as Error).message });
    } finally {
      setBusy(null);
    }
  };

  const renderTargetOptions = () => {
    if (!isDoubao) {
      return targetLangs.map((l) => (
        <option key={l.code} value={l.code}>
          {l.name} ({l.code})
        </option>
      ));
    }
    return (
      <>
        <option value="zhen">中英文自动反转互译 (zhen)</option>
        <optgroup label="支持实时声音复刻（16 种语种）">
          {doubaoCloneLangs.map((l) => (
            <option key={l.code} value={l.code}>
              {l.name} ({l.code})
            </option>
          ))}
        </optgroup>
        {!form.voiceClone && doubaoExtraLangs.length > 0 && (
          <optgroup label="更多语种（需指定固定音色，共 48 种）">
            {doubaoExtraLangs.map((l) => (
              <option key={l.code} value={l.code}>
                {l.name} ({l.code})
              </option>
            ))}
          </optgroup>
        )}
      </>
    );
  };

  return (
    <div className="space-y-5">
      <Card glow={form.enabled}>
        <CardHeader
          icon={Languages}
          title="通话实时同声翻译"
          subtitle="通话时自动识别对方语言并实时翻译，同时将你说的话模仿你的音色翻译为对方语言"
          action={<Switch checked={form.enabled} onChange={(v) => set({ enabled: v })} label="允许在通话栏快捷开启" />}
        />
        <CardBody className="space-y-4">
          {data.problem && !dirty && (
            <Alert tone="warn" title="还不能开始翻译">
              {data.problem}
            </Alert>
          )}

          <div className="grid gap-4 sm:grid-cols-2">
            <Field
              label="对方语音翻译为（默认听译语言）"
              hint={
                isDoubao
                  ? "开启声音复刻时支持 16 种目标语种及中英互译（zhen）；源/目语种至少一方须为中文或英文"
                  : "打开通话同声翻译后，默认自动识别对方语言并翻译成该语言"
              }
            >
              <Select
                value={form.defaultListenTarget}
                onChange={(e) => {
                  const v = e.target.value;
                  if (isDoubao && v === "zhen") {
                    set({ defaultListenTarget: "zhen", defaultSourceLang: "zhen" });
                  } else if (isDoubao && form.defaultSourceLang === "zhen") {
                    set({ defaultListenTarget: v, defaultSourceLang: "auto" });
                  } else {
                    set({ defaultListenTarget: v });
                  }
                }}
              >
                {renderTargetOptions()}
              </Select>
            </Field>
            <Field label="我方语音翻译为（默认对方语言）" hint="对方只会听到模型模仿你音色翻译后的语音，不会听到原声">
              <Select value={form.defaultSpeakTarget} onChange={(e) => set({ defaultSpeakTarget: e.target.value })}>
                {renderTargetOptions()}
              </Select>
            </Field>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <Field label={`默认对方原声音量（${Math.round(form.defaultOrigVolume * 100)}%）`} hint="通话时仍可在通话控制面板拖动滑块实时微调">
              <input
                type="range"
                min={0}
                max={100}
                value={Math.round(form.defaultOrigVolume * 100)}
                onChange={(e) => set({ defaultOrigVolume: Number(e.target.value) / 100 })}
                className="w-full accent-accent"
              />
            </Field>
            <Field label={`默认同声翻译音量（${Math.round(form.defaultTransVolume * 100)}%）`} hint="建议保持 80%–100%，原声调低至 20%–30% 听感最清晰">
              <input
                type="range"
                min={0}
                max={100}
                value={Math.round(form.defaultTransVolume * 100)}
                onChange={(e) => set({ defaultTransVolume: Number(e.target.value) / 100 })}
                className="w-full accent-accent"
              />
            </Field>
          </div>

          <div className="flex items-start justify-between gap-4">
            <div>
              <p className="text-sm font-medium">开启同声翻译时默认展开实时双语字幕</p>
              <p className="mt-0.5 text-xs text-muted">字幕显示在通话栏上方，支持通话中随时折叠或展开</p>
            </div>
            <Switch checked={form.showSubtitles} onChange={(v) => set({ showSubtitles: v })} label="默认展开双语字幕" />
          </div>

          <Collapsible
            icon={Cpu}
            title="模型与接口"
            subtitle={`${
              customModel
                ? `自定义 · ${form.model || "未填模型"} · ${form.url ? "自定义地址" : "未填地址"}`
                : `${models.find((m) => m.id === form.model)?.name ?? form.model} · ${
                    isDoubao
                      ? mode === "auto"
                        ? "火山引擎官方默认（volc.service_type.10053）"
                        : "自定义地址"
                      : { auto: "跟随智能分类", "cn-beijing": "华北2（北京）", "ap-southeast-1": "新加坡（国际站）", custom: "自定义地址" }[mode]
                  }`
            }${currentApiKey === null && hasCurrentOwnKey ? " · 已配独立 API Key" : ""}`}
            defaultOpen={true}
          >
            <div className="space-y-2">
              <div className="text-[13px] font-medium">实时同声翻译模型</div>
              <div className="grid gap-2 sm:grid-cols-2 lg:grid-cols-3">
                {models.map((m) => {
                  const active = !customModel && form.model === m.id;
                  const hasModelKey =
                    modelApiKeys[m.id] !== undefined
                      ? !!modelApiKeys[m.id]
                      : !!(
                          data.modelKeyHints?.[m.id] ||
                          data.modelKeyHints?.[`${m.id}@cn-beijing`] ||
                          data.modelKeyHints?.[`${m.id}@ap-southeast-1`] ||
                          modelApiKeys[`${m.id}@cn-beijing`] ||
                          modelApiKeys[`${m.id}@ap-southeast-1`]
                        );
                  return (
                    <button
                      key={m.id}
                      type="button"
                      onClick={() => {
                        setCustomModel(false);
                        pickModel(m.id);
                      }}
                      className={clsx("rounded-2xl px-3.5 py-3 text-left ring-1 transition", active ? "bg-accent/10 ring-accent/50" : "bg-panel-2 ring-line hover:ring-line-strong")}
                    >
                      <div className="flex items-center justify-between gap-2 text-sm font-medium">
                        <span className="truncate">{m.name}</span>
                        <span className="flex shrink-0 items-center gap-1.5">
                          {hasModelKey && <span className="rounded-md bg-ok/12 px-1.5 py-0.5 text-[10px] font-medium text-ok">已配 Key</span>}
                          {active && <CheckCircle2 className="size-4 text-accent" />}
                        </span>
                      </div>
                      <div className="mt-0.5 text-[11px] text-muted">{m.note}</div>
                    </button>
                  );
                })}
                <button
                  type="button"
                  onClick={enterCustomModel}
                  className={clsx("rounded-2xl px-3.5 py-3 text-left ring-1 transition", customModel ? "bg-accent/10 ring-accent/50" : "bg-panel-2 ring-line hover:ring-line-strong")}
                >
                  <div className="flex items-center justify-between gap-2 text-sm font-medium">
                    自定义
                    {customModel && <CheckCircle2 className="size-4 shrink-0 text-accent" />}
                  </div>
                  <div className="mt-0.5 text-[11px] text-muted">填写其他实时翻译模型与接口地址</div>
                </button>
              </div>
            </div>

            {customModel ? (
              <>
                <Field label="WebSocket 地址" hint="填写兼容实时同声翻译协议的 WebSocket 接口地址（以 wss:// 开头）">
                  <Input
                    value={form.url}
                    onChange={(e) => set({ url: e.target.value.trim() })}
                    placeholder="wss://..."
                    className="font-mono text-xs"
                  />
                  {form.url && <p className="mt-1 font-mono text-[11px] break-all text-subtle">实际连接：{effective}</p>}
                </Field>
                <Field label="模型名称" hint="填写目标实时翻译模型 ID，如 qwen3.8-livetranslate-flash-realtime 或 doubao-ast-2.0">
                  <Input
                    value={form.model}
                    onChange={(e) => set({ model: e.target.value.trim() })}
                    placeholder="填写自定义模型名称"
                    className="font-mono"
                  />
                </Field>
              </>
            ) : (
              <div className="space-y-2">
                <div className="text-[13px] font-medium">接口地址</div>
                <Segmented
                  size="sm"
                  value={isDoubao ? (mode === "custom" ? "custom" : "auto") : mode}
                  onChange={pickMode}
                  options={
                    isDoubao
                      ? [
                          { value: "auto", label: "火山引擎官方默认" },
                          { value: "custom", label: "自定义地址" },
                        ]
                      : [
                          { value: "auto", label: "跟随智能分类" },
                          { value: "cn-beijing", label: "华北2（北京）" },
                          { value: "ap-southeast-1", label: "新加坡（国际站）" },
                          { value: "custom", label: "自定义" },
                        ]
                  }
                />
                {!isDoubao && (mode === "ap-southeast-1" || mode === "cn-beijing") && (
                  <Field
                    label={
                      <span>
                        业务空间 ID <span className="text-bad">*</span>
                      </span>
                    }
                    hint={
                      mode === "cn-beijing"
                        ? "必填，形如 ws-xxxxxxxx。华北2（北京）与新加坡（国际站）的业务空间 ID 和 API Key 独立分开，不共享"
                        : "必填，形如 ws-xxxxxxxx。新加坡（国际站）与华北2（北京）的业务空间 ID 和 API Key 独立分开，不共享"
                    }
                  >
                    <Input
                      value={workspace}
                      onChange={(e) => changeWorkspace(e.target.value.trim())}
                      placeholder="必填，请填写阿里云百炼业务空间 ID，形如 ws-xxxxxxxx"
                      className="font-mono"
                    />
                  </Field>
                )}
                {mode === "custom" && (
                  <Input
                    value={form.url}
                    onChange={(e) => set({ url: e.target.value.trim() })}
                    placeholder={isDoubao ? DOUBAO_ENDPOINT : QWEN_BEIJING_PUBLIC}
                    className="font-mono text-xs"
                  />
                )}
                <p className="font-mono text-[11px] break-all text-subtle">
                  实际连接：{effective}
                  {isDoubao ? " · 资源 ID：volc.service_type.10053" : ""}
                </p>
              </div>
            )}

            <Field
              label={
                isDoubao && form.appId
                  ? "Access Token（旧版控制台 · 独立保存）"
                  : !isDoubao && !customModel && mode === "cn-beijing"
                    ? "API Key（华北2 北京 · 独立保存）"
                    : !isDoubao && !customModel && mode === "ap-southeast-1"
                      ? "API Key（新加坡 国际站 · 独立保存）"
                      : "API Key（当前模型独立保存）"
              }
              hint={
                currentApiKey === null && hasCurrentOwnKey
                  ? `已单独保存：${currentKeyHint}。${
                      !isDoubao && (mode === "cn-beijing" || mode === "ap-southeast-1")
                        ? "华北2（北京）与新加坡（国际站）API Key 独立保存、互不共享。"
                        : "每个模型独立加密保存，切换模型互不影响。"
                    }`
                  : isDoubao
                    ? form.appId
                      ? "正在使用旧版控制台鉴权（X-Api-App-Id + X-Api-Access-Key）；如使用新版控制台 API Key，清空下方旧版 APP ID 即可。"
                      : "请填写「豆包语音新版控制台 → API Key 管理」中的 API Key（无需填写 APP ID，自动携带 X-Api-Resource-Id: volc.service_type.10053；请确保对应项目已开通“同声传译 2.0”）。"
                    : mode === "cn-beijing" || mode === "ap-southeast-1"
                      ? "华北2（北京）与新加坡（国际站）的 API Key 独立分开保存，不共享同一个；请填写对应地区的阿里云百炼 API Key。"
                      : data.hasSharedKey
                        ? "每个模型独立保存专属 API Key（切换模型互不影响）。留空时将回退使用“智能分类”里的百炼 Key。"
                        : "每个模型独立保存专属 API Key（切换模型互不影响）。请填写该模型对应的阿里云百炼 API Key。"
              }
            >
              {currentApiKey === null && hasCurrentOwnKey ? (
                <div className="flex gap-2">
                  <Input
                    value={currentKeyHint}
                    disabled
                    readOnly
                    tabIndex={-1}
                    className="font-mono select-none pointer-events-none bg-panel-2"
                  />
                  <Button onClick={() => setCurrentApiKey("")}>更换</Button>
                </div>
              ) : (
                <div className="flex gap-2">
                  <Input
                    type="password"
                    value={currentApiKey ?? ""}
                    onChange={(e) => setCurrentApiKey(e.target.value)}
                    placeholder={
                      isDoubao
                        ? form.appId
                          ? "填写旧版控制台 Access Token"
                          : "填写豆包语音新版控制台 API Key"
                        : !customModel && mode === "auto" && data.hasSharedKey
                          ? "留空：回退使用智能分类的百炼 Key"
                          : "sk-..."
                    }
                    className="font-mono"
                    autoComplete="off"
                  />
                  {currentApiKey !== null && (
                    <Button variant="ghost" onClick={() => setCurrentApiKey(null)}>
                      取消
                    </Button>
                  )}
                </div>
              )}
            </Field>

            {isDoubao && !customModel && (
              <div className="pt-1">
                <button
                  type="button"
                  onClick={() => setShowLegacyAuth(!showLegacyAuth)}
                  className="inline-flex items-center gap-1 text-xs text-muted hover:text-fg"
                >
                  {showLegacyAuth ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}
                  旧版控制台兼容（可选 APP ID，新版控制台无需填写）
                </button>
                {showLegacyAuth && (
                  <div className="mt-2 rounded-2xl bg-panel-2 p-3 ring-1 ring-line">
                    <Field
                      label="旧版控制台 APP ID（留空则使用新版 X-Api-Key）"
                      hint="仅在使用火山引擎旧版语音控制台 Access Token 鉴权时填写；使用新版控制台 API Key 时请保持留空"
                    >
                      <Input
                        value={form.appId ?? ""}
                        onChange={(e) => set({ appId: e.target.value.trim() })}
                        placeholder="新版控制台请留空；旧版控制台填写应用 APP ID"
                        className="font-mono"
                      />
                    </Field>
                  </div>
                )}
              </div>
            )}

            {!customModel && (isDoubao ? <DoubaoTranslateGuide /> : <QwenTranslateGuide />)}
          </Collapsible>

          <Collapsible
            icon={Mic2}
            title="音色复刻、语种与词典"
            subtitle={form.voiceClone ? "实时声音复刻已开启（模仿说话者音色）" : `使用固定音色：${form.voice || "默认"}`}
          >
            <div className="flex items-start justify-between gap-4">
              <div>
                <p className="text-sm font-medium">实时模仿说话者音色（声音复刻）</p>
                <p className="mt-0.5 text-xs text-muted">
                  {isDoubao
                    ? "豆包同声传译 2.0 在 S2S 模式下不指定音色即自动零样本实时复刻原说话人音色（支持 16 种目标语种）；关闭后可指定固定音色支持 48 种语种"
                    : "千问支持从通话语音中实时提取并复刻说话人音色（单人通话推荐“首次提取”，多人交替推荐“每次更新”）"}
                </p>
              </div>
              <Switch checked={form.voiceClone} onChange={toggleVoiceClone} label="声音复刻" />
            </div>

            {!isDoubao && form.voiceClone && (
              <Field label="千问声音复刻频率">
                <Segmented
                  size="sm"
                  value={form.cloneFrequency}
                  onChange={(v) => set({ cloneFrequency: v as "once" | "always" })}
                  options={[
                    { value: "once", label: "首次提取（推荐 · 电话单人更稳）" },
                    { value: "always", label: "每次更新（适合多人轮流发言）" },
                  ]}
                />
              </Field>
            )}

            {!form.voiceClone && (
              <div className="grid gap-4 sm:grid-cols-2">
                {isDoubao ? (
                  <>
                    <Field label="固定音色 ID（speaker_id）" hint="填写豆包 TTS 精品音色或声音复刻音色 ID，如 zh_female_vv_uranus_bigtts">
                      <Input
                        value={form.voice}
                        onChange={(e) => set({ voice: e.target.value.trim() })}
                        placeholder="zh_female_vv_uranus_bigtts"
                        className="font-mono"
                      />
                    </Field>
                    <Field label="音色资源 ID（tts_resource_id）" hint="选择复刻音色（seed-icl-*）时系统将自动开启 is_custom_speaker">
                      <Select value={form.ttsResourceId || "seed-tts-2.0"} onChange={(e) => set({ ttsResourceId: e.target.value })}>
                        {doubaoTTSResources.map((r) => (
                          <option key={r.id} value={r.id}>
                            {r.name}
                          </option>
                        ))}
                      </Select>
                    </Field>
                  </>
                ) : (
                  <Field label="千问固定音色">
                    <Select value={form.voice} onChange={(e) => set({ voice: e.target.value })}>
                      {qwenVoices.map((v) => (
                        <option key={v.id} value={v.id}>
                          {v.name}
                        </option>
                      ))}
                    </Select>
                  </Field>
                )}
              </div>
            )}

            {isDoubao && (
              <>
                <div className="grid gap-4 sm:grid-cols-2">
                  <Field
                    label="默认对方源语言"
                    hint="支持 48 语种、9 种中文方言、中英自动识别（auto）及中英反转互译（zhen）；方言与 auto 目标限中/英文"
                  >
                    <Select
                      value={form.defaultSourceLang}
                      onChange={(e) => {
                        const v = e.target.value;
                        if (v === "zhen") {
                          set({ defaultSourceLang: "zhen", defaultListenTarget: "zhen" });
                        } else if (form.defaultListenTarget === "zhen") {
                          set({ defaultSourceLang: v, defaultListenTarget: "zh" });
                        } else {
                          set({ defaultSourceLang: v });
                        }
                      }}
                    >
                      <optgroup label="自动与互译模式">
                        {(doubaoAutoModes.length > 0
                          ? doubaoAutoModes
                          : [
                              { code: "auto", name: "中英混合自动识别" },
                              { code: "zhen", name: "中英文自动反转互译" },
                            ]
                        ).map((l) => (
                          <option key={l.code} value={l.code}>
                            {l.name} ({l.code})
                          </option>
                        ))}
                      </optgroup>
                      <optgroup label="常用语种（16 种）">
                        {doubaoCloneLangs.map((l) => (
                          <option key={l.code} value={l.code}>
                            {l.name} ({l.code})
                          </option>
                        ))}
                      </optgroup>
                      {doubaoExtraLangs.length > 0 && (
                        <optgroup label="更多语种（共 48 语种）">
                          {doubaoExtraLangs.map((l) => (
                            <option key={l.code} value={l.code}>
                              {l.name} ({l.code})
                            </option>
                          ))}
                        </optgroup>
                      )}
                      {doubaoDialects.length > 0 && (
                        <optgroup label="中文方言（9 种，支持译为中文/英文）">
                          {doubaoDialects.map((l) => (
                            <option key={l.code} value={l.code}>
                              {l.name} ({l.code})
                            </option>
                          ))}
                        </optgroup>
                      )}
                    </Select>
                  </Field>
                  <Field label={`豆包输出语速（${form.speechRate}，0 为原速）`} hint="范围 -50（0.5 倍速）到 100（2.0 倍速）">
                    <input
                      type="range"
                      min={-50}
                      max={100}
                      value={form.speechRate}
                      onChange={(e) => set({ speechRate: Number(e.target.value) })}
                      className="w-full accent-accent"
                    />
                  </Field>
                </div>

                <div className="flex items-start justify-between gap-4">
                  <div>
                    <p className="text-sm font-medium">通话音频降噪（denoise）</p>
                    <p className="mt-0.5 text-xs text-muted">开启后自动抑制电话线路底噪与环境杂音，提升识别与翻译准确度</p>
                  </div>
                  <Switch checked={form.denoise ?? true} onChange={(v) => set({ denoise: v })} label="音频降噪" />
                </div>
              </>
            )}

            <div className={clsx("grid gap-4", isDoubao && "sm:grid-cols-2")}>
              <Field
                label="专业术语词典（可选）"
                hint={
                  isDoubao
                    ? "每行一条“原文=译文”，透传至豆包 corpus.glossary_list（覆盖中↔英双向、中→多语种）"
                    : "每行一条“原文=译文”，例如：SimCallHub=SimCallHub"
                }
              >
                <Textarea
                  rows={3}
                  value={phrasesText}
                  onChange={(e) => setPhrasesText(e.target.value)}
                  placeholder={"人工智能=Artificial Intelligence\n验证码=verification code"}
                  className="font-mono text-xs"
                />
              </Field>
              {isDoubao && (
                <Field
                  label="识别热词（可选）"
                  hint="每行一个行业词或人名，透传至豆包 corpus.hot_words_list，提升识别准确度（热词+术语合计最多 1000 条）"
                >
                  <Textarea
                    rows={3}
                    value={hotWordsText}
                    onChange={(e) => setHotWordsText(e.target.value)}
                    placeholder={"SimCallHub\nVoWiFi\n群晖 NAS"}
                    className="font-mono text-xs"
                  />
                </Field>
              )}
            </div>
          </Collapsible>

          {testResult && (
            <Alert tone={testResult.ok ? "ok" : "bad"} title={testResult.ok ? "连接成功" : "连接失败"} icon={testResult.ok ? Check : ShieldAlert}>
              {testResult.text}
            </Alert>
          )}

          <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
            <Button icon={FlaskConical} loading={busy === "test"} disabled={busy !== null} onClick={test}>
              测试连接
            </Button>
            <Button variant="primary" icon={Save} loading={busy === "save"} disabled={busy !== null || !dirty} onClick={save}>
              保存设置
            </Button>
          </div>
        </CardBody>
      </Card>
    </div>
  );
}
