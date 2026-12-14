#import <Carbon/Carbon.h>
#import <Foundation/Foundation.h>

// Convert the accelerator saved by v2 to a Carbon key on the current layout.
BOOL SSCopyAccelerator(NSString *accelerator, UInt32 *code, UInt32 *mods);
