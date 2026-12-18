export const EMBED_PROTOCOL: 'railgrid.embed.v1';
export const MIN_HEIGHT_PX: 120;
export const MAX_HEIGHT_PX: 1400;
export const MAX_PROPS_BYTES: 8192;
export const MAX_PROPOSAL_BYTES: 16384;

export type EmbedSurface = 'document' | 'slides';
export type EmbedMode = 'view' | 'edit';
export type EmbedTheme = 'light' | 'dark';
export type EmbedCapability = 'autoHeight' | 'propsUpdate' | 'proposals';

export interface EmbedHostState {
  surface: EmbedSurface;
  mode: EmbedMode;
  theme: EmbedTheme;
  blockId: string;
  widgetId?: string;
  props: Record<string, unknown>;
}

export interface ConnectRailgridEmbedOptions {
  capabilities?: EmbedCapability[];
  targetOrigin?: string;
  window?: Window;
  ResizeObserver?: typeof ResizeObserver;
}

export interface RailgridEmbedClient {
  readonly isEmbedded: boolean;
  getState(): EmbedHostState | null;
  onInit(callback: (state: EmbedHostState) => void): () => void;
  onThemeChange(callback: (theme: EmbedTheme) => void): () => void;
  onModeChange(callback: (mode: EmbedMode) => void): () => void;
  onPropsChange(callback: (props: Record<string, unknown>) => void): () => void;
  reportHeight(heightPx: number): boolean;
  enableAutoHeight(element?: Element): () => void;
  updateProps(props: Record<string, unknown>): boolean;
  proposeSummary(markdown: string, title?: string): boolean;
  destroy(): void;
}

export function clampHeight(height: number): number;
export function connectRailgridEmbed(options?: ConnectRailgridEmbedOptions): RailgridEmbedClient;
