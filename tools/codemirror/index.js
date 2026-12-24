// The parts of CodeMirror the editor uses, bundled into
// internal/app/web/vendor/codemirror. Languages are split into chunks that
// load when a file needs them. To rebuild: npm ci && npm run build
export { EditorState, StateEffect, StateField, Compartment, Prec, RangeSet, Text, EditorSelection, countColumn } from '@codemirror/state';
export {
  EditorView, keymap, lineNumbers, gutter, GutterMarker, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars, highlightWhitespace,
  drawSelection, dropCursor, rectangularSelection, crosshairCursor,
} from '@codemirror/view';
export {
  LanguageDescription, HighlightStyle, syntaxHighlighting, indentUnit, indentOnInput, bracketMatching, foldGutter, foldKeymap, foldAll, unfoldAll, foldService, StreamLanguage,
} from '@codemirror/language';
export {
  defaultKeymap, history, historyKeymap, indentWithTab, undo, redo, copyLineDown, deleteLine, moveLineUp, moveLineDown, toggleComment, toggleBlockComment,
  cursorMatchingBracket, selectAll, indentMore, indentLess,
} from '@codemirror/commands';
export { search, searchKeymap, openSearchPanel, findNext, findPrevious, gotoLine, selectNextOccurrence, highlightSelectionMatches } from '@codemirror/search';
export { autocompletion, completionKeymap, completeAnyWord, closeBrackets, closeBracketsKeymap } from '@codemirror/autocomplete';
export { MergeView } from '@codemirror/merge';
export { languages } from '@codemirror/language-data';
export { tags } from '@lezer/highlight';
