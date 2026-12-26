<script setup lang="ts">
import ColorModeSelector from "./ColorModeSelector.vue";
import type { ColorPreference } from "./mediaCapabilities";
import type { QualityLevel } from "./playerTypes";
import type { QualitySelection } from "./qualitySelection";

defineProps<{
  qualitySelection: QualitySelection;
  originalDescription: string;
  originalAvailable: boolean;
  originalUnavailableReason: string;
  availableLevels: QualityLevel[];
  sourceHDR: boolean;
  colorPreference: ColorPreference;
  hdrSupported: boolean;
}>();

const emit = defineEmits<{
  selectQuality: [selection: QualitySelection];
  selectColorMode: [mode: ColorPreference];
}>();
</script>

<template>
  <div :class="['quality-menu-content', { 'has-hdr': sourceHDR }]">
    <div v-if="sourceHDR" class="quality-popover-header">
      <ColorModeSelector
        :value="colorPreference"
        :hdr-supported="hdrSupported"
        @select="emit('selectColorMode', $event)"
      />
    </div>
    <div class="quality-options">
      <button
        :class="{ selected: qualitySelection.kind === 'auto' }"
        aria-label="Automatic quality"
        @click="emit('selectQuality', { kind: 'auto' })"
      >
        Auto
      </button>
      <button
        :class="{ selected: qualitySelection.kind === 'original' }"
        aria-label="Original quality"
        :disabled="!originalAvailable"
        :title="originalAvailable ? originalDescription : originalUnavailableReason"
        @click="emit('selectQuality', { kind: 'original' })"
      >
        Original
      </button>
      <button
        v-for="(level, index) in availableLevels"
        :key="index"
        :class="{ selected: qualitySelection.kind === 'level' && qualitySelection.index === index }"
        :aria-label="`${level.height}p quality`"
        @click="emit('selectQuality', { kind: 'level', index })"
      >
        {{ level.height }}p
      </button>
    </div>
  </div>
</template>
