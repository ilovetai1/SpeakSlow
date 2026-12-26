#import <AppKit/AppKit.h>

typedef NS_OPTIONS(NSInteger, SSOutputFlags) {
  SSOutputPaste = 1,
  SSOutputReturn = 2,
};
typedef NSString * (^SSOutputCheck)(void);
typedef void (^SSOutputDone)(NSString *error);

// The insert operation reports its native acknowledgement exactly once. A
// clipboard insert can be queued, so it receives a check to repeat on dispatch.
void SSDeliverDictation(NSInteger (^settings)(void), SSOutputCheck target,
                        void (^insert)(SSOutputCheck, SSOutputDone),
                        SSOutputCheck postReturn, SSOutputDone complete);

// Wait only while the original target is still eligible. Completion receives
// nil on cancellation or timeout, including cancellation during an AX call.
void SSRetryComposerFocus(BOOL (^stillStarting)(void), id (^readFocus)(void),
                          void (^captured)(id));
// A window query must identify one focused editor, never just a text field.
// unpublished is true ONLY after a complete search with no specific focus.
// A partial tree, ambiguous target or focused non-editor must not allow paste.
id SSFocusedEditorInWindow(id window, NSArray *(^attributes)(id), BOOL *unpublished);
BOOL SSWebEditorApp(NSString *bundle);
void SSRequestEditorTree(NSString *bundle, AXError (^request)(NSString *attribute));
BOOL SSFocusContainer(NSString *role);
BOOL SSTextEditorRole(NSString *role);
void SSWaitForModifiers(BOOL (^held)(void), SSOutputCheck validate, SSOutputDone done);
BOOL SSPostPaste(void (^post)(CGEventRef event));

// AppKit/AX both express text ranges in UTF-16 code units.
NSRange SSComboSelection(NSRange selection, NSString *bundle, NSNumber *characterCount);
NSRange SSInsertedRange(NSRange selection, NSString *text);
BOOL SSFieldReceivedText(NSRange inserted, NSRange selection,
                         NSString *expected, NSString *observed);

typedef NS_ENUM(NSInteger, SSReceipt) {
  SSReceiptUnknown, SSReceiptPending, SSReceiptConfirmed
};

// Retry only a read, never the insertion. Unreadable fields and lost focus
// terminate immediately, even if the application reported a successful edit.
typedef SSReceipt (^SSReceiptCheck)(NSString **issue);
void SSAwaitReceipt(SSReceiptCheck read, BOOL clipboard, BOOL wantsReturn,
                    SSOutputDone done);

BOOL SSDeliveryFocusMatches(NSUInteger start, NSUInteger delivery, NSUInteger current, BOOL fieldKnown, BOOL windowKnown, BOOL identityMatches);
