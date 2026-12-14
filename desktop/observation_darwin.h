#import <AppKit/AppKit.h>
#import <ApplicationServices/ApplicationServices.h>

BOOL SSPrepareCorrection(long long gen, NSRunningApplication *app, id element, NSString *text);
void SSConfirmCorrection(long long gen, BOOL asynchronous);
void SSStopCorrection(void);
void SSStopCorrectionForGeneration(long long gen);
