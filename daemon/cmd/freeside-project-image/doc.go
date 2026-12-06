// Command freeside-project-image manually exercises the reusable project-image
// builder that freesided onboard will later invoke directly.
//
// With -reuse-if-admissible and -source, it first looks for an image already
// recorded in -db that serves the request, and returns it without building.
// The checks mirror onboarding's reuse of an admitted image: the same
// repository, recipe, base, preparation command, toolchain directories, and
// destination; this binary's toolchain and preparation sources; admissibility
// at -commit over the inputs read from -source; and the image still present in
// the local container store at its recorded digest. Any failed check refuses
// that candidate and the next older one is tried; with none left it builds as
// it would without the flag. In that mode the last stderr line on success is
// image_source=reused or image_source=built, so a script can tell which ran.
package main
